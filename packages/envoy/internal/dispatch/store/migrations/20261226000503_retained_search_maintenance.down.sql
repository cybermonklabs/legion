<<<<<<< 05a4f6ee
drop trigger asks_search_term_queue_delete on public.asks;
drop trigger comments_search_term_queue_delete on public.comments;
drop trigger issues_search_term_queue_delete on public.issues;
drop trigger messages_search_term_queue_delete on public.messages;
drop trigger search_term_queue_source_drain on public.search_term_queue;
drop trigger search_term_queue_source_truncate on public.search_term_queue;

create or replace function asks_search_term_queue() returns trigger language plpgsql security invoker as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  if tg_op = 'DELETE' then
    insert into search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('ask', old.id, old.issue_key, coalesce(old.artifact_id, old.block_artifact_id), previous);
  else
    insert into search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('ask', new.id, new.issue_key, coalesce(new.artifact_id, new.block_artifact_id), previous);
  end if;
  return null;
end $$;
alter function public.asks_search_term_queue() reset all;
grant execute on function public.asks_search_term_queue() to public;

create or replace function comments_search_term_queue() returns trigger language plpgsql security invoker as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  if tg_op = 'DELETE' then
    insert into search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('comment', old.id, old.issue_key, old.artifact_id, previous);
  else
    insert into search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('comment', new.id, new.issue_key, new.artifact_id, previous);
  end if;
  return null;
end $$;
alter function public.comments_search_term_queue() reset all;
grant execute on function public.comments_search_term_queue() to public;

create or replace function issues_search_term_queue() returns trigger language plpgsql security invoker as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  if tg_op = 'DELETE' then
    insert into search_term_queue (kind, issue_key, old_search) values ('issue', old.key, previous);
  else
    insert into search_term_queue (kind, issue_key, old_search) values ('issue', new.key, previous);
  end if;
  return null;
end $$;
alter function public.issues_search_term_queue() reset all;
grant execute on function public.issues_search_term_queue() to public;

create or replace function messages_search_term_queue() returns trigger language plpgsql security invoker as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  if tg_op = 'DELETE' then
    insert into search_term_queue (kind, item_id, issue_key, old_search)
    values ('message', old.id, old.issue_key, previous);
  else
    insert into search_term_queue (kind, item_id, issue_key, old_search)
    values ('message', new.id, new.issue_key, previous);
  end if;
  return null;
end $$;
alter function public.messages_search_term_queue() reset all;
grant execute on function public.messages_search_term_queue() to public;

create or replace function document_search_term_queue() returns trigger language plpgsql security invoker as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  insert into search_term_queue (kind, artifact_id, old_search)
  values ('document', new.artifact_id, previous);
  return null;
end $$;
alter function public.document_search_term_queue() reset all;
grant execute on function public.document_search_term_queue() to public;

create or replace function public.search_term_queue_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.search_term_queue%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_6_present boolean := false; source_fact_6_project text; source_fact_6_owner text; source_fact_6_parties text[];
source_1_present boolean := false;
source_fact_7_present boolean := false; source_fact_7_project text; source_fact_7_owner text; source_fact_7_parties text[];
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_4_present boolean := false; source_fact_4_project text; source_fact_4_owner text; source_fact_4_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];
source_4_present boolean := false;
source_fact_2_values text[] := '{}'::text[];
source_fact_5_present boolean := false; source_fact_5_project text; source_fact_5_owner text; source_fact_5_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_6.present, false), source_home_6.project, source_home_6.owner, source_home_6.parties into source_0_present, source_fact_6_present, source_fact_6_project, source_fact_6_owner, source_fact_6_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_6 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_7.present, false), source_home_7.project, source_home_7.owner, source_home_7.parties into source_1_present, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_7 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind)) then
if (t.kind = 'ask') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) then
    perform 1 from public.asks p where (p.id = t.item_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id = t.item_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_4.present, false), source_home_4.project, source_home_4.owner, source_home_4.parties into source_2_present, source_fact_1_values, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_4 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind)) then
if (t.kind = 'comment') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id = t.item_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.comments p where (p.id = t.item_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_3_present, source_fact_0_values, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind)) then
if (t.kind = 'message') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) then
    perform 1 from public.messages p where (p.id = t.item_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.messages p where (p.id = t.item_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_5.present, false), source_home_5.project, source_home_5.owner, source_home_5.parties into source_4_present, source_fact_2_values, source_fact_5_present, source_fact_5_project, source_fact_5_owner, source_fact_5_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_5 on true;
end if;
end if;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_0_values) as person union all select unnest(source_fact_1_values) as person union all select unnest(source_fact_2_values) as person union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present union all select 1 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 2 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 3 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 4 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_0_values) as person union all select unnest(source_fact_1_values) as person union all select unnest(source_fact_2_values) as person union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present union all select 1 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 2 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 3 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present union all select 4 as place, (source_fact_7_project)::text as project, (source_fact_7_owner)::text as owner, (source_fact_7_parties)::text[] as parties where source_fact_7_present) homes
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
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "copied_reader_people", "issue_key", "item_id", "kind", "owner", "parties", "project_key", "reader_person" on public.search_term_queue for each row execute function public.search_term_queue_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.search_term_queue for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.search_term_queue_row_security_stamp();
alter table public.search_term_queue enable trigger zz_row_security_stamp;
drop policy dispatch_row_security on public.search_term_queue;
create policy dispatch_row_security on public.search_term_queue to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))));

drop function public.dispatch_search_term_fill(tid, tid);
drop function public.dispatch_search_term_enqueue(text, text, uuid, uuid, tsvector, jsonb, jsonb);
drop function public.dispatch_search_term_capture_live(public.search_term_queue);
drop function public.dispatch_search_term_source_drain();
drop function public.dispatch_search_term_source_truncate();
drop function public.dispatch_search_term_protection_complete(jsonb, jsonb);
drop function public.dispatch_search_term_protection(jsonb, jsonb);
drop function public.dispatch_search_term_source_keys(jsonb);
drop table public.search_term_queue_sources;
alter table public.search_term_queue
  drop column target_project_keys,
  drop column target_owner_required,
  drop column target_parties,
  drop column copied_project_keys,
  drop column copied_owner_required,
  drop column copied_parties;

||||||| d853902591c6066fe414bd7f2036c97f2a665487
drop trigger asks_search_term_queue_delete on public.asks;
drop trigger comments_search_term_queue_delete on public.comments;
drop trigger issues_search_term_queue_delete on public.issues;
drop trigger messages_search_term_queue_delete on public.messages;
drop trigger search_term_queue_source_drain on public.search_term_queue;
drop trigger search_term_queue_source_truncate on public.search_term_queue;

create or replace function asks_search_term_queue() returns trigger language plpgsql security invoker as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  if tg_op = 'DELETE' then
    insert into search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('ask', old.id, old.issue_key, coalesce(old.artifact_id, old.block_artifact_id), previous);
  else
    insert into search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('ask', new.id, new.issue_key, coalesce(new.artifact_id, new.block_artifact_id), previous);
  end if;
  return null;
end $$;
alter function public.asks_search_term_queue() reset all;
grant execute on function public.asks_search_term_queue() to public;

create or replace function comments_search_term_queue() returns trigger language plpgsql security invoker as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  if tg_op = 'DELETE' then
    insert into search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('comment', old.id, old.issue_key, old.artifact_id, previous);
  else
    insert into search_term_queue (kind, item_id, issue_key, artifact_id, old_search)
    values ('comment', new.id, new.issue_key, new.artifact_id, previous);
  end if;
  return null;
end $$;
alter function public.comments_search_term_queue() reset all;
grant execute on function public.comments_search_term_queue() to public;

create or replace function issues_search_term_queue() returns trigger language plpgsql security invoker as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  if tg_op = 'DELETE' then
    insert into search_term_queue (kind, issue_key, old_search) values ('issue', old.key, previous);
  else
    insert into search_term_queue (kind, issue_key, old_search) values ('issue', new.key, previous);
  end if;
  return null;
end $$;
alter function public.issues_search_term_queue() reset all;
grant execute on function public.issues_search_term_queue() to public;

create or replace function messages_search_term_queue() returns trigger language plpgsql security invoker as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  if tg_op = 'DELETE' then
    insert into search_term_queue (kind, item_id, issue_key, old_search)
    values ('message', old.id, old.issue_key, previous);
  else
    insert into search_term_queue (kind, item_id, issue_key, old_search)
    values ('message', new.id, new.issue_key, previous);
  end if;
  return null;
end $$;
alter function public.messages_search_term_queue() reset all;
grant execute on function public.messages_search_term_queue() to public;

create or replace function document_search_term_queue() returns trigger language plpgsql security invoker as $$
declare
  previous tsvector;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); end if;
  insert into search_term_queue (kind, artifact_id, old_search)
  values ('document', new.artifact_id, previous);
  return null;
end $$;
alter function public.document_search_term_queue() reset all;
grant execute on function public.document_search_term_queue() to public;

create or replace function public.search_term_queue_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.search_term_queue%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_5_present boolean := false; source_fact_5_project text; source_fact_5_owner text; source_fact_5_parties text[];
source_1_present boolean := false;
source_fact_6_present boolean := false; source_fact_6_project text; source_fact_6_owner text; source_fact_6_parties text[];
source_2_present boolean := false;
source_fact_1_values text[] := '{}'::text[];
source_fact_3_present boolean := false; source_fact_3_project text; source_fact_3_owner text; source_fact_3_parties text[];
source_3_present boolean := false;
source_fact_0_values text[] := '{}'::text[];
source_fact_2_present boolean := false; source_fact_2_project text; source_fact_2_owner text; source_fact_2_parties text[];
source_4_present boolean := false;
source_fact_4_present boolean := false; source_fact_4_project text; source_fact_4_owner text; source_fact_4_parties text[];

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.issue_key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_5.present, false), source_home_5.project, source_home_5.owner, source_home_5.parties into source_0_present, source_fact_5_present, source_fact_5_project, source_fact_5_owner, source_fact_5_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_5 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id)) then
if true then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.artifact_id is distinct from old.artifact_id) then
    perform 1 from public.artifacts p where (p.id = t.artifact_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_6.present, false), source_home_6.project, source_home_6.owner, source_home_6.parties into source_1_present, source_fact_6_present, source_fact_6_project, source_fact_6_owner, source_fact_6_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_6 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind)) then
if (t.kind = 'ask') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) then
    perform 1 from public.asks p where (p.id = t.item_id) order by p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id = t.item_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_2_present, source_fact_1_values, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind)) then
if (t.kind = 'comment') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) then
    perform 1 from public.comments p where (p.id = t.item_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.comments p where (p.id = t.item_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_2.present, false), source_home_2.project, source_home_2.owner, source_home_2.parties into source_3_present, source_fact_0_values, source_fact_2_present, source_fact_2_project, source_fact_2_owner, source_fact_2_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_2 on true;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind)) then
if (t.kind = 'message') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) then
    perform 1 from public.messages p where (p.id = t.item_id) order by p.created_at, p.id for key share;
  end if;
  with source_rows as materialized (select p.owner, p.parties, p.project_key from public.messages p where (p.id = t.item_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_4.present, false), source_home_4.project, source_home_4.owner, source_home_4.parties into source_4_present, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_4 on true;
end if;
end if;
if tg_op = 'INSERT' or new.copied_reader_people is null or was_unfilled or copy_replacing then
  new.copied_reader_people := array(select distinct person from (select unnest(new.copied_reader_people) as person union all select null::text as person where false) readers where person is not null order by person);
end if;
t := new;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_0_values) as person union all select unnest(source_fact_1_values) as person union all select unnest(t.copied_reader_people) as person union all select person from (select null::text as person where false) source where t.copied_reader_people is null) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present union all select 1 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present union all select 2 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 3 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 4 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties, (select case when count(distinct person) > 1 then '' else min(person) end from (select unnest(source_fact_0_values) as person union all select unnest(source_fact_1_values) as person union all select unnest(t.copied_reader_people) as person) readers) as key_reader_person from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_2_project)::text as project, (source_fact_2_owner)::text as owner, (source_fact_2_parties)::text[] as parties where source_fact_2_present union all select 1 as place, (source_fact_3_project)::text as project, (source_fact_3_owner)::text as owner, (source_fact_3_parties)::text[] as parties where source_fact_3_present union all select 2 as place, (source_fact_4_project)::text as project, (source_fact_4_owner)::text as owner, (source_fact_4_parties)::text[] as parties where source_fact_4_present union all select 3 as place, (source_fact_5_project)::text as project, (source_fact_5_owner)::text as owner, (source_fact_5_parties)::text[] as parties where source_fact_5_present union all select 4 as place, (source_fact_6_project)::text as project, (source_fact_6_owner)::text as owner, (source_fact_6_parties)::text[] as parties where source_fact_6_present) homes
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
create or replace trigger zz_row_security_stamp before insert or update of "artifact_id", "copied_reader_people", "issue_key", "item_id", "kind", "owner", "parties", "project_key", "reader_person" on public.search_term_queue for each row execute function public.search_term_queue_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.search_term_queue for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.search_term_queue_row_security_stamp();
alter table public.search_term_queue enable trigger zz_row_security_stamp;
drop policy dispatch_row_security on public.search_term_queue;
create policy dispatch_row_security on public.search_term_queue to dispatch_app using ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[])))) with check ((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))));

drop function public.dispatch_search_term_fill(tid, tid);
drop function public.dispatch_search_term_enqueue(text, text, uuid, uuid, tsvector, jsonb, jsonb);
drop function public.dispatch_search_term_capture_live(public.search_term_queue);
drop function public.dispatch_search_term_source_drain();
drop function public.dispatch_search_term_source_truncate();
drop function public.dispatch_search_term_protection_complete(jsonb, jsonb);
drop function public.dispatch_search_term_protection(jsonb, jsonb);
drop function public.dispatch_search_term_source_keys(jsonb);
drop table public.search_term_queue_sources;
alter table public.search_term_queue
  drop column target_project_keys,
  drop column target_owner_required,
  drop column target_parties,
  drop column copied_project_keys,
  drop column copied_owner_required,
  drop column copied_parties;

=======
>>>>>>> origin/legion/i19-e812
create or replace function public.search_coverage_issue_refresh(p_key text) returns void
language plpgsql security invoker as $$
begin
  loop
    perform 1 from public.search_coverage_issues where key = p_key for update;
    exit when found;
    insert into public.search_coverage_issues (key, has_text, matched, model, dead, waited_since, inputs)
    values (p_key, false, false, '', false, pg_catalog.now(), '')
    on conflict (key) do nothing;
  end loop;
  perform 1 from public.issues where key = p_key;
  if not found then
    delete from public.search_coverage_issues where key = p_key;
    return;
  end if;
  update public.search_coverage_issues s
  set has_text = issue.has_text, matched = issue.matched, model = issue.model,
      dead = issue.dead, waited_since = issue.waited_since, inputs = issue.inputs
  from (
    select c.key, c.has_text, c.matched,
           case when c.matched then coalesce(c.model, '') else '' end as model,
           c.dead, c.waited_since, c.inputs
    from (
      select i.key,
             (pg_catalog.ascii(i.title) between 33 and 126
              or public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)) ~ '[^[:space:]]') as has_text,
             coalesce(e.embedding is not null and e.embedded_hash = case
               when r.source = src.issue_source then e.content_hash
               else pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(
                 public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)), 'UTF8')), 'hex')
             end, false) as matched,
             e.model,
             coalesce(e.dead, false) as dead,
             greatest(e.pending_since, i.created_at) as waited_since,
             public.search_coverage_issue_inputs(src.issue_source, i.created_at, e.id, e.xmin) as inputs
      from public.issues i
      left join lateral (
        select v.id, v.xmin
        from public.artifact_versions v
        where v.artifact_id = (select a.id from public.artifacts a where a.issue_key = i.key and a.is_primary)
        order by v.number desc
        limit 1
      ) spec on true
      left join public.embeddings e on e.kind = 'issue' and e.id = i.key
      left join public.embedding_issue_sources r on r.key = i.key
      cross join lateral (
        select coalesce(spec.id::text, '-') || ':' || coalesce(spec.xmin::text, '-') || ':'
          || coalesce(e.content_hash, '-') || ':' || i.title as issue_source
      ) src
      where i.key = p_key
    ) c
  ) issue
  where s.key = issue.key
    and (s.has_text, s.matched, s.model, s.dead, s.waited_since, s.inputs)
      is distinct from (issue.has_text, issue.matched, issue.model, issue.dead, issue.waited_since, issue.inputs);
end $$;
alter function public.search_coverage_issue_refresh(text) reset all;
grant execute on function public.search_coverage_issue_refresh(text) to public;

create or replace function public.search_coverage_issues_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.search_coverage_issues%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.key is distinct from old.key); copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
t := new;
if true then
if (t.key) is not null then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.search_coverage_issues_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update of "key", "project_key" on public.search_coverage_issues for each row execute function public.search_coverage_issues_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.search_coverage_issues for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.search_coverage_issues_row_security_stamp();
<<<<<<< 05a4f6ee
create or replace function public.artifacts_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id) and t.id = any(array[p.ref_key, p.id::text]) order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id) and t.id = any(array[p.ref_key, p.id::text]);
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
else
  if not (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then return null; end if;
  perform 1 from public.artifacts held where held.ctid = new.ctid for update;
  if old.subject_project is null and old.owner is null and (new.subject_project is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_versions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.artifact_versions t, (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.artifact_versions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_versions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.artifact_versions t, (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.artifact_versions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'asks' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.asks t, (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.asks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'asks' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.asks t, (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.asks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'comments' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.comments t, (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.created_at, t.id for update of t;
end if;
update public.comments t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'comments' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.comments t, (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.created_at, t.id for update of t;
end if;
update public.comments t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'check_results' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.check_results t, (select (new).*) p where p.id = t.check_artifact_id order by t.id for update of t;
end if;
update public.check_results t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_results' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.check_results t, (select (old).*) p where p.id = t.check_artifact_id order by t.id for update of t;
end if;
update public.check_results t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.check_artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'definitions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.definitions t, (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'definitions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.definitions t, (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind in ('artifact', 'document') and (p.ref_key = t.from_id or p.id::text = t.from_id) and t.from_id = any(array[p.ref_key, p.id::text])) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.from_id, '#', 1) and split_part(t.from_id, '#', 1) collate "C" = p.ref_key and t.from_id collate "C" >= p.ref_key and t.from_id collate "C" < p.ref_key || '$') or (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind in ('artifact', 'document') and (p.ref_key = t.from_id or p.id::text = t.from_id) and t.from_id = any(array[p.ref_key, p.id::text])) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.from_id, '#', 1) and split_part(t.from_id, '#', 1) collate "C" = p.ref_key and t.from_id collate "C" >= p.ref_key and t.from_id collate "C" < p.ref_key || '$') or (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.artifact_id) or (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.artifact_id) or (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'graph_nodes' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.graph_nodes t, (select (new).*) p where (t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id) and t.id = any(array[p.ref_key, p.id::text])) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.id, '#', 1) and split_part(t.id, '#', 1) collate "C" = p.ref_key and t.id collate "C" >= p.ref_key and t.id collate "C" < p.ref_key || '$') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id) and t.id = any(array[p.ref_key, p.id::text])) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.id, '#', 1) and split_part(t.id, '#', 1) collate "C" = p.ref_key and t.id collate "C" >= p.ref_key and t.id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'graph_nodes' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.graph_nodes t, (select (old).*) p where (t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id) and t.id = any(array[p.ref_key, p.id::text])) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.id, '#', 1) and split_part(t.id, '#', 1) collate "C" = p.ref_key and t.id collate "C" >= p.ref_key and t.id collate "C" < p.ref_key || '$') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where (t.kind in ('artifact', 'document') and (p.ref_key = t.id or p.id::text = t.id) and t.id = any(array[p.ref_key, p.id::text])) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.id, '#', 1) and split_part(t.id, '#', 1) collate "C" = p.ref_key and t.id collate "C" >= p.ref_key and t.id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind in ('artifact', 'document') and (p.ref_key = t.to_id or p.id::text = t.to_id) and t.to_id = any(array[p.ref_key, p.id::text])) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.to_id, '#', 1) and split_part(t.to_id, '#', 1) collate "C" = p.ref_key and t.to_id collate "C" >= p.ref_key and t.to_id collate "C" < p.ref_key || '$');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.embeddings t, (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1);
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.embeddings t, (select (old).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1);
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'artifact_deletions' = any(started)) then
update public.artifact_deletions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'artifact_deletions' = any(started)) then
update public.artifact_deletions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'artifact_retirements' = any(started)) then
update public.artifact_retirements t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'artifact_retirements' = any(started)) then
update public.artifact_retirements t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_reviews' = any(started)) then
update public.artifact_reviews t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_reviews' = any(started)) then
update public.artifact_reviews t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'artifact_version_counts' = any(started)) then
update public.artifact_version_counts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'artifact_version_counts' = any(started)) then
update public.artifact_version_counts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'check_state_sets' = any(started)) then
update public.check_state_sets t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_state_sets' = any(started)) then
update public.check_state_sets t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.check_artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'check_states' = any(started)) then
update public.check_states t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_states' = any(started)) then
update public.check_states t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.check_artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'comment_watermarks' = any(started)) then
update public.comment_watermarks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_watermarks' = any(started)) then
update public.comment_watermarks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'decision_keeps' = any(started)) then
update public.decision_keeps t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'decision_keeps' = any(started)) then
update public.decision_keeps t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_ask_block_authors' = any(started)) then
update public.doc_ask_block_authors t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_ask_block_authors' = any(started)) then
update public.doc_ask_block_authors t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_closed_edit_sources' = any(started)) then
update public.doc_closed_edit_sources t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_closed_edit_sources' = any(started)) then
update public.doc_closed_edit_sources t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_conditional_edit_queue' = any(started)) then
update public.doc_conditional_edit_queue t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_conditional_edit_queue' = any(started)) then
update public.doc_conditional_edit_queue t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_guarded_ranges' = any(started)) then
update public.doc_guarded_ranges t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_guarded_ranges' = any(started)) then
update public.doc_guarded_ranges t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_pending_authors' = any(started)) then
update public.doc_pending_authors t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_pending_authors' = any(started)) then
update public.doc_pending_authors t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_refused_clients' = any(started)) then
update public.doc_refused_clients t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_refused_clients' = any(started)) then
update public.doc_refused_clients t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_retired_clients' = any(started)) then
update public.doc_retired_clients t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_retired_clients' = any(started)) then
update public.doc_retired_clients t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_block_versions' = any(started)) then
update public.document_block_versions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_block_versions' = any(started)) then
update public.document_block_versions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_blocks' = any(started)) then
update public.document_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_blocks' = any(started)) then
update public.document_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_edit_notices' = any(started)) then
update public.document_edit_notices t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_edit_notices' = any(started)) then
update public.document_edit_notices t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_search' = any(started)) then
update public.document_search t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_search' = any(started)) then
update public.document_search t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1) and t.owner_key = p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1) and t.owner_key = p.id::text;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'file_text' = any(started)) then
update public.file_text t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'file_text' = any(started)) then
update public.file_text t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'document' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'document' and p.id::text = (t.data ->> 'id');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'document' and p.id::text = t.item_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'question_document_revisions' = any(started)) then
update public.question_document_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'question_document_revisions' = any(started)) then
update public.question_document_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'question_owner_revisions' = any(started)) then
update public.question_owner_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'question_owner_revisions' = any(started)) then
update public.question_owner_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'question_version_revisions' = any(started)) then
update public.question_version_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'question_version_revisions' = any(started)) then
update public.question_version_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'reference_excerpt_freshness' = any(started)) then
update public.reference_excerpt_freshness t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'reference_excerpt_freshness' = any(started)) then
update public.reference_excerpt_freshness t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'reference_excerpt_owed' = any(started)) then
update public.reference_excerpt_owed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'reference_excerpt_owed' = any(started)) then
update public.reference_excerpt_owed t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'document' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'document' and p.id::text = t.id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'user_document_reads' = any(started)) then
update public.user_document_reads t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'user_document_reads' = any(started)) then
update public.user_document_reads t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.source_artifact_id) or (t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id) and t.suggested_id = any(array[p.ref_key, p.id::text])) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1) and split_part(t.suggested_id, '#', 1) collate "C" = p.ref_key and t.suggested_id collate "C" >= p.ref_key and t.suggested_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.source_artifact_id) or (t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id) and t.suggested_id = any(array[p.ref_key, p.id::text])) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1) and split_part(t.suggested_id, '#', 1) collate "C" = p.ref_key and t.suggested_id collate "C" >= p.ref_key and t.suggested_id collate "C" < p.ref_key || '$');
end if;
end if;
return null;
end
$$;
revoke all on function public.artifacts_row_security_propagate() from public;
create or replace function public.asks_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.comments p, (select (new).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'ask' and p.id::text = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.asks held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.comments p, (select (new).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
if (new.id is distinct from old.id) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.comments p, (select (old).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (old).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
end if;
if (started is null or 'definitions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.definitions t, (select (new).*) p where p.id = t.ask_id order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'definitions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.definitions t, (select (old).*) p where p.id = t.ask_id order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'ask' and p.id::text = t.from_id) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'ask/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2) and split_part(t.from_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.from_id collate "C" >= 'ask/' || p.id::text and t.from_id collate "C" < 'ask/' || p.id::text || '0') or (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'ask' and p.id::text = t.from_id) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'ask/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2) and split_part(t.from_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.from_id collate "C" >= 'ask/' || p.id::text and t.from_id collate "C" < 'ask/' || p.id::text || '0') or (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.ask_id) or (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.ask_id) or (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where (t.kind = 'ask' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'ask/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.id collate "C" >= 'ask/' || p.id::text and t.id collate "C" < 'ask/' || p.id::text || '0') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind = 'ask' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'ask/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.id collate "C" >= 'ask/' || p.id::text and t.id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where (t.kind = 'ask' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'ask/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.id collate "C" >= 'ask/' || p.id::text and t.id collate "C" < 'ask/' || p.id::text || '0') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where (t.kind = 'ask' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'ask/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.id collate "C" >= 'ask/' || p.id::text and t.id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'ask' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'ask/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.to_id collate "C" >= 'ask/' || p.id::text and t.to_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (new).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'ask/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'ask/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (old).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'ask/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'ask/' || p.id::text;
end if;
if (started is null or 'answer_agreements' = any(started)) then
update public.answer_agreements t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'answer_agreements' = any(started)) then
update public.answer_agreements t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_block_state' = any(started)) then
update public.ask_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_state' = any(started)) then
update public.ask_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_block_texts' = any(started)) then
update public.ask_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_texts' = any(started)) then
update public.ask_block_texts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_blocks' = any(started)) then
update public.ask_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_blocks' = any(started)) then
update public.ask_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_followers' = any(started)) then
update public.ask_followers t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_followers' = any(started)) then
update public.ask_followers t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_rewrites' = any(started)) then
update public.ask_rewrites t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_rewrites' = any(started)) then
update public.ask_rewrites t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'ask/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'ask/' || p.id::text;
end if;
if (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'ask' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'ask' and p.id::text = (t.data ->> 'id');
end if;
if (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.item_id;
end if;
if (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'push_waits' = any(started)) then
update public.push_waits t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'push_waits' = any(started)) then
update public.push_waits t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.id;
end if;
if (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask' and p.id = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask' and p.id = t.item_id;
end if;
if (started is null or 'user_ask_snooze' = any(started)) then
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_ask_snooze' = any(started)) then
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id = t.thread_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id = t.thread_id;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.source_ask_id) or (t.suggested_kind = 'ask' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.suggested_id collate "C" >= 'ask/' || p.id::text and t.suggested_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.source_ask_id) or (t.suggested_kind = 'ask' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.suggested_id collate "C" >= 'ask/' || p.id::text and t.suggested_id collate "C" < 'ask/' || p.id::text || '0');
end if;
end if;
return null;
end
$$;
revoke all on function public.asks_row_security_propagate() from public;
create or replace function public.comments_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.comments p, (select (new).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'comment' and p.id::text = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.comments held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (new).*) p where p.id = t.comment_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (old).*) p where p.id = t.comment_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.comments p, (select (new).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
if (new.id is distinct from old.id) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.comments p, (select (old).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (old).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
end if;
if (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'comment' and p.id::text = t.from_id) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'comment/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2) and split_part(t.from_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.from_id collate "C" >= 'comment/' || p.id::text and t.from_id collate "C" < 'comment/' || p.id::text || '0') or (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'comment' and p.id::text = t.from_id) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'comment/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2) and split_part(t.from_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.from_id collate "C" >= 'comment/' || p.id::text and t.from_id collate "C" < 'comment/' || p.id::text || '0') or (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.comment_id) or (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.comment_id) or (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where (t.kind = 'comment' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'comment/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.id collate "C" >= 'comment/' || p.id::text and t.id collate "C" < 'comment/' || p.id::text || '0') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind = 'comment' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'comment/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.id collate "C" >= 'comment/' || p.id::text and t.id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where (t.kind = 'comment' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'comment/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.id collate "C" >= 'comment/' || p.id::text and t.id collate "C" < 'comment/' || p.id::text || '0') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where (t.kind = 'comment' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'comment/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.id collate "C" >= 'comment/' || p.id::text and t.id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'comment' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'comment/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.to_id collate "C" >= 'comment/' || p.id::text and t.to_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (new).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'comment/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'comment/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (old).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'comment/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'comment/' || p.id::text;
end if;
if (started is null or 'comment_block_state' = any(started)) then
update public.comment_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_state' = any(started)) then
update public.comment_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_block_texts' = any(started)) then
update public.comment_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_texts' = any(started)) then
update public.comment_block_texts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_blocks' = any(started)) then
update public.comment_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_blocks' = any(started)) then
update public.comment_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_fallback_copies' = any(started)) then
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_fallback_copies' = any(started)) then
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_mentions' = any(started)) then
update public.comment_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_mentions' = any(started)) then
update public.comment_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_thread_follows' = any(started)) then
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_thread_follows' = any(started)) then
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'comment/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'comment/' || p.id::text;
end if;
if (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'comment' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'comment' and p.id::text = (t.data ->> 'id');
end if;
if (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.item_id;
end if;
if (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind = 'comment' and p.id = t.post_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (old).*) p where t.post_kind = 'comment' and p.id = t.post_id;
end if;
if (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.id;
end if;
if (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment' and p.id = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment' and p.id = t.item_id;
end if;
if (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id = t.thread_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id = t.thread_id;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (t.suggested_kind = 'comment' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.suggested_id collate "C" >= 'comment/' || p.id::text and t.suggested_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (t.suggested_kind = 'comment' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.suggested_id collate "C" >= 'comment/' || p.id::text and t.suggested_id collate "C" < 'comment/' || p.id::text || '0');
end if;
end if;
return null;
end
$$;
revoke all on function public.comments_row_security_propagate() from public;
create or replace function public.messages_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.messages p, (select (new).*) t where p.in_reply_to = t.id order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (new).*) t where p.in_reply_to = t.id;
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
if tg_op = 'INSERT' then
  perform 1 from public.graph_nodes t, (select (new).*) p where t.kind = 'message' and p.id::text = t.id order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id::text = t.id;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then return null; end if;
  perform 1 from public.messages held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (new).*) p where p.id = t.message_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (old).*) p where p.id = t.message_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.messages p, (select (new).*) t where p.in_reply_to = t.id order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (new).*) t where p.in_reply_to = t.id;
end if;
if (new.id is distinct from old.id) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.messages p, (select (old).*) t where p.in_reply_to = t.id order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (old).*) t where p.in_reply_to = t.id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.broadcast_id is distinct from old.broadcast_id) then
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
end if;
if (new.broadcast_id is distinct from old.broadcast_id) then
update public.broadcasts p set "project_key" = p."project_key" from (select (old).*) t where p.id = t.broadcast_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (new).*) p where (t.from_kind = 'message' and p.id::text = t.from_id) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'message/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2) and split_part(t.from_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.from_id collate "C" >= 'message/' || p.id::text and t.from_id collate "C" < 'message/' || p.id::text || '0') or (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'refs' = any(started)) then
update public.refs t set "project_key" = t."project_key" from (select (old).*) p where (t.from_kind = 'message' and p.id::text = t.from_id) or (t.from_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.from_id like 'message/%' and p.id::text = split_part(split_part(t.from_id, '#', 1), '/', 2) and split_part(t.from_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.from_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.from_id collate "C" >= 'message/' || p.id::text and t.from_id collate "C" < 'message/' || p.id::text || '0') or (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_refs' = any(started)) then
update public.ask_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'block_refs' = any(started)) then
update public.block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_refs' = any(started)) then
update public.comment_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.message_id) or (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_refs' = any(started)) then
update public.message_block_refs t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.message_id) or (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.graph_nodes t, (select (new).*) p where (t.kind = 'message' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'message/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.id collate "C" >= 'message/' || p.id::text and t.id collate "C" < 'message/' || p.id::text || '0') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (new).*) p where (t.kind = 'message' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'message/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.id collate "C" >= 'message/' || p.id::text and t.id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_nodes' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.graph_nodes t, (select (old).*) p where (t.kind = 'message' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'message/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.id collate "C" >= 'message/' || p.id::text and t.id collate "C" < 'message/' || p.id::text || '0') order by t.kind, t.id for update of t;
end if;
update public.graph_nodes t set "subject_project" = t."subject_project" from (select (old).*) p where (t.kind = 'message' and p.id::text = t.id) or (t.kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.id like 'message/%' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.id collate "C" >= 'message/' || p.id::text and t.id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'workflow_tuples' = any(started)) then
update public.workflow_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (new).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'graph_tuples' = any(started)) then
update public.graph_tuples t set "project_key" = t."project_key" from (select (old).*) p where (t.to_kind = 'message' and p.id::text = t.to_id) or (t.to_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.to_id like 'message/%' and p.id::text = split_part(split_part(t.to_id, '#', 1), '/', 2) and split_part(t.to_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.to_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.to_id collate "C" >= 'message/' || p.id::text and t.to_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.embeddings t, (select (new).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'message/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'message/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.embeddings t, (select (old).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'message/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'message/' || p.id::text;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'message/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'message/' || p.id::text;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'message' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'message' and p.id::text = (t.data ->> 'id');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message' and p.id::text = t.item_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (old).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'message_block_state' = any(started)) then
update public.message_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_state' = any(started)) then
update public.message_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'message_blocks' = any(started)) then
update public.message_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_blocks' = any(started)) then
update public.message_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'message_send_request_keys' = any(started)) then
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_send_request_keys' = any(started)) then
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'message' and p.id::text = t.id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message' and p.id = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message' and p.id = t.item_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'user_agent_thread_dismissed' = any(started)) then
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_agent_thread_dismissed' = any(started)) then
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id = t.thread_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'message' and p.id = t.thread_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (t.suggested_kind = 'message' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.suggested_id collate "C" >= 'message/' || p.id::text and t.suggested_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (t.suggested_kind = 'message' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.suggested_id collate "C" >= 'message/' || p.id::text and t.suggested_id collate "C" < 'message/' || p.id::text || '0');
end if;
end if;
return null;
end
$$;
revoke all on function public.messages_row_security_propagate() from public;
||||||| d853902591c6066fe414bd7f2036c97f2a665487
create or replace function public.artifacts_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
else
  if not (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then return null; end if;
  perform 1 from public.artifacts held where held.ctid = new.ctid for update;
  if old.subject_project is null and old.owner is null and (new.subject_project is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_versions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.artifact_versions t, (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.artifact_versions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_versions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.artifact_versions t, (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.artifact_versions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'asks' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.asks t, (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.asks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'asks' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.asks t, (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.asks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'comments' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.comments t, (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.created_at, t.id for update of t;
end if;
update public.comments t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'comments' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.comments t, (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.created_at, t.id for update of t;
end if;
update public.comments t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'check_results' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.check_results t, (select (new).*) p where p.id = t.check_artifact_id order by t.id for update of t;
end if;
update public.check_results t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_results' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.check_results t, (select (old).*) p where p.id = t.check_artifact_id order by t.id for update of t;
end if;
update public.check_results t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.check_artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'definitions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.definitions t, (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'definitions' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.definitions t, (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.embeddings t, (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1);
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id or new.ref_key is distinct from old.ref_key) then
  perform 1 from public.embeddings t, (select (old).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1) order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'document_block' and p.id::text = split_part(t.id, '#', 1);
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'artifact_deletions' = any(started)) then
update public.artifact_deletions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'artifact_deletions' = any(started)) then
update public.artifact_deletions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'artifact_retirements' = any(started)) then
update public.artifact_retirements t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'artifact_retirements' = any(started)) then
update public.artifact_retirements t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_reviews' = any(started)) then
update public.artifact_reviews t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'artifact_reviews' = any(started)) then
update public.artifact_reviews t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'artifact_version_counts' = any(started)) then
update public.artifact_version_counts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'artifact_version_counts' = any(started)) then
update public.artifact_version_counts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'check_state_sets' = any(started)) then
update public.check_state_sets t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_state_sets' = any(started)) then
update public.check_state_sets t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.check_artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'check_states' = any(started)) then
update public.check_states t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.check_artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'check_states' = any(started)) then
update public.check_states t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.check_artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'comment_watermarks' = any(started)) then
update public.comment_watermarks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_watermarks' = any(started)) then
update public.comment_watermarks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'decision_keeps' = any(started)) then
update public.decision_keeps t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'decision_keeps' = any(started)) then
update public.decision_keeps t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_ask_block_authors' = any(started)) then
update public.doc_ask_block_authors t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_ask_block_authors' = any(started)) then
update public.doc_ask_block_authors t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_closed_edit_sources' = any(started)) then
update public.doc_closed_edit_sources t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_closed_edit_sources' = any(started)) then
update public.doc_closed_edit_sources t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_conditional_edit_queue' = any(started)) then
update public.doc_conditional_edit_queue t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_conditional_edit_queue' = any(started)) then
update public.doc_conditional_edit_queue t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_guarded_ranges' = any(started)) then
update public.doc_guarded_ranges t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_guarded_ranges' = any(started)) then
update public.doc_guarded_ranges t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_pending_authors' = any(started)) then
update public.doc_pending_authors t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_pending_authors' = any(started)) then
update public.doc_pending_authors t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_refused_clients' = any(started)) then
update public.doc_refused_clients t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_refused_clients' = any(started)) then
update public.doc_refused_clients t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'doc_retired_clients' = any(started)) then
update public.doc_retired_clients t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'doc_retired_clients' = any(started)) then
update public.doc_retired_clients t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_block_versions' = any(started)) then
update public.document_block_versions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_block_versions' = any(started)) then
update public.document_block_versions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_blocks' = any(started)) then
update public.document_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_blocks' = any(started)) then
update public.document_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_edit_notices' = any(started)) then
update public.document_edit_notices t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_edit_notices' = any(started)) then
update public.document_edit_notices t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'document_search' = any(started)) then
update public.document_search t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'document_search' = any(started)) then
update public.document_search t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1) and t.owner_key = p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'document_block' and p.id::text = split_part(t.owner_key, '#', 1) and t.owner_key = p.id::text;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'file_text' = any(started)) then
update public.file_text t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'file_text' = any(started)) then
update public.file_text t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'document' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'document' and p.id::text = (t.data ->> 'id');
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'document' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'document' and p.id::text = t.item_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'question_document_revisions' = any(started)) then
update public.question_document_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'question_document_revisions' = any(started)) then
update public.question_document_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'question_owner_revisions' = any(started)) then
update public.question_owner_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'question_owner_revisions' = any(started)) then
update public.question_owner_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'question_version_revisions' = any(started)) then
update public.question_version_revisions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'question_version_revisions' = any(started)) then
update public.question_version_revisions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'reference_excerpt_freshness' = any(started)) then
update public.reference_excerpt_freshness t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'reference_excerpt_freshness' = any(started)) then
update public.reference_excerpt_freshness t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'reference_excerpt_owed' = any(started)) then
update public.reference_excerpt_owed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'reference_excerpt_owed' = any(started)) then
update public.reference_excerpt_owed t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'document' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'document' and p.id::text = t.id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id) and (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'user_document_reads' = any(started)) then
update public.user_document_reads t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.id is distinct from old.id or new.project_key is distinct from old.project_key or new.session_id is distinct from old.session_id) and (started is null or 'user_document_reads' = any(started)) then
update public.user_document_reads t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.artifact_id and p.session_id is null and p.project_key is not null;
end if;
if (new.subject_project is distinct from old.subject_project or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.source_artifact_id) or (t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id) and t.suggested_id = any(array[p.ref_key, p.id::text])) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1) and split_part(t.suggested_id, '#', 1) collate "C" = p.ref_key and t.suggested_id collate "C" >= p.ref_key and t.suggested_id collate "C" < p.ref_key || '$');
end if;
if (new.id is distinct from old.id or new.ref_key is distinct from old.ref_key) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.source_artifact_id) or (t.suggested_kind in ('artifact', 'document') and (p.ref_key = t.suggested_id or p.id::text = t.suggested_id) and t.suggested_id = any(array[p.ref_key, p.id::text])) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and p.ref_key = split_part(t.suggested_id, '#', 1) and split_part(t.suggested_id, '#', 1) collate "C" = p.ref_key and t.suggested_id collate "C" >= p.ref_key and t.suggested_id collate "C" < p.ref_key || '$');
end if;
end if;
return null;
end
$$;
revoke all on function public.artifacts_row_security_propagate() from public;
create or replace function public.asks_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.comments p, (select (new).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.asks held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.comments p, (select (new).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
if (new.id is distinct from old.id) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.comments p, (select (old).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (old).*) t where p.ask_id = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
end if;
if (started is null or 'definitions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.definitions t, (select (new).*) p where p.id = t.ask_id order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'definitions' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.definitions t, (select (old).*) p where p.id = t.ask_id order by t.id for update of t;
end if;
update public.definitions t set "project" = t."project" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (new).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'ask/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'ask/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (old).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'ask/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'ask/' || p.id::text;
end if;
if (started is null or 'answer_agreements' = any(started)) then
update public.answer_agreements t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'answer_agreements' = any(started)) then
update public.answer_agreements t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_block_state' = any(started)) then
update public.ask_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_state' = any(started)) then
update public.ask_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_block_texts' = any(started)) then
update public.ask_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_block_texts' = any(started)) then
update public.ask_block_texts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_blocks' = any(started)) then
update public.ask_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_blocks' = any(started)) then
update public.ask_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_followers' = any(started)) then
update public.ask_followers t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_followers' = any(started)) then
update public.ask_followers t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'ask_rewrites' = any(started)) then
update public.ask_rewrites t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'ask_rewrites' = any(started)) then
update public.ask_rewrites t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'ask/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask_part' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'ask/' || p.id::text;
end if;
if (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'ask' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'ask' and p.id::text = (t.data ->> 'id');
end if;
if (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.item_id;
end if;
if (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'push_waits' = any(started)) then
update public.push_waits t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'push_waits' = any(started)) then
update public.push_waits t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id::text = t.id;
end if;
if (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'ask' and p.id = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'ask' and p.id = t.item_id;
end if;
if (started is null or 'user_ask_snooze' = any(started)) then
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.ask_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_ask_snooze' = any(started)) then
update public.user_ask_snooze t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.ask_id;
end if;
if (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'ask' and p.id = t.thread_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'ask' and p.id = t.thread_id;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (p.id = t.source_ask_id) or (t.suggested_kind = 'ask' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.suggested_id collate "C" >= 'ask/' || p.id::text and t.suggested_id collate "C" < 'ask/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (p.id = t.source_ask_id) or (t.suggested_kind = 'ask' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'ask/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'ask/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'ask/' || p.id::text || '0' and t.suggested_id collate "C" >= 'ask/' || p.id::text and t.suggested_id collate "C" < 'ask/' || p.id::text || '0');
end if;
end if;
return null;
end
$$;
revoke all on function public.asks_row_security_propagate() from public;
create or replace function public.comments_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.comments p, (select (new).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then return null; end if;
  perform 1 from public.comments held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (new).*) p where p.id = t.comment_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (old).*) p where p.id = t.comment_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.comments p, (select (new).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (new).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
if (new.id is distinct from old.id) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.comments p, (select (old).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null) order by p.created_at, p.id for update of p;
end if;
update public.comments p set "project_key" = p."project_key" from (select (old).*) t where p.reply_to = t.id and exists (select from public.artifacts file where file.id = p.artifact_id and file.session_id is not null);
end if;
if (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (new).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'comment/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'comment/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.reader_person is distinct from old.reader_person or new.id is distinct from old.id) then
  perform 1 from public.embeddings t, (select (old).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'comment/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'comment/' || p.id::text;
end if;
if (started is null or 'comment_block_state' = any(started)) then
update public.comment_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_state' = any(started)) then
update public.comment_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_block_texts' = any(started)) then
update public.comment_block_texts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_block_texts' = any(started)) then
update public.comment_block_texts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_blocks' = any(started)) then
update public.comment_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_blocks' = any(started)) then
update public.comment_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_fallback_copies' = any(started)) then
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_fallback_copies' = any(started)) then
update public.comment_fallback_copies t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_mentions' = any(started)) then
update public.comment_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_mentions' = any(started)) then
update public.comment_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'comment_thread_follows' = any(started)) then
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'comment_thread_follows' = any(started)) then
update public.comment_thread_follows t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'comment/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'comment/' || p.id::text;
end if;
if (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'comment' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'comment' and p.id::text = (t.data ->> 'id');
end if;
if (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.item_id;
end if;
if (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.comment_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.comment_id;
end if;
if (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind = 'comment' and p.id = t.post_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (old).*) p where t.post_kind = 'comment' and p.id = t.post_id;
end if;
if (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id::text = t.id;
end if;
if (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'comment' and p.id = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'comment' and p.id = t.item_id;
end if;
if (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'comment' and p.id = t.thread_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'comment' and p.id = t.thread_id;
end if;
if (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (t.suggested_kind = 'comment' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.suggested_id collate "C" >= 'comment/' || p.id::text and t.suggested_id collate "C" < 'comment/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (t.suggested_kind = 'comment' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'comment/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'comment/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'comment/' || p.id::text || '0' and t.suggested_id collate "C" >= 'comment/' || p.id::text and t.suggested_id collate "C" < 'comment/' || p.id::text || '0');
end if;
end if;
return null;
end
$$;
revoke all on function public.comments_row_security_propagate() from public;
create or replace function public.messages_row_security_propagate() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
declare started text[];
begin
if tg_op = 'INSERT' then
if tg_op = 'INSERT' then
  perform 1 from public.messages p, (select (new).*) t where p.in_reply_to = t.id order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (new).*) t where p.in_reply_to = t.id;
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
else
  if not (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then return null; end if;
  perform 1 from public.messages held where held.ctid = new.ctid for update;
  if old.project_key is null and old.owner is null and (new.project_key is not null or new.owner is not null) then
    started := array(select fill.table_name from public.key_fills fill where fill.started_at is not null);
  end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (new).*) p where p.id = t.message_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from (select t.* from public.going_request_posts t, (select (old).*) p where p.id = t.message_id) t, public.going_requests p where p.id = t.request_id order by p.id for no key update of p;
end if;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.messages p, (select (new).*) t where p.in_reply_to = t.id order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (new).*) t where p.in_reply_to = t.id;
end if;
if (new.id is distinct from old.id) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.messages p, (select (old).*) t where p.in_reply_to = t.id order by p.created_at, p.id for update of p;
end if;
update public.messages p set "project_key" = p."project_key" from (select (old).*) t where p.in_reply_to = t.id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_posts' = any(started)) then
update public.going_request_posts t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.broadcast_id is distinct from old.broadcast_id) then
update public.broadcasts p set "project_key" = p."project_key" from (select (new).*) t where p.id = t.broadcast_id;
end if;
if (new.broadcast_id is distinct from old.broadcast_id) then
update public.broadcasts p set "project_key" = p."project_key" from (select (old).*) t where p.id = t.broadcast_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.embeddings t, (select (new).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'message/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'message/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embeddings' = any(started)) then
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id or new.broadcast_id is distinct from old.broadcast_id) then
  perform 1 from public.embeddings t, (select (old).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'message/' || p.id::text order by t.kind, t.id for update of t;
end if;
update public.embeddings t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.id, '#', 1), '/', 2) and split_part(t.id, '#', 1) = 'message/' || p.id::text;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'message/' || p.id::text;
end if;
if (new.id is distinct from old.id) and (started is null or 'embedding_window_states' = any(started)) then
update public.embedding_window_states t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message_block' and p.id::text = split_part(split_part(t.owner_key, '#', 1), '/', 2) and t.owner_key = 'message/' || p.id::text;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (new).*) p where t.name = 'item' and (t.data ->> 'kind') = 'message' and p.id::text = (t.data ->> 'id');
end if;
if (new.id is distinct from old.id) and (started is null or 'going_events' = any(started)) then
update public.going_events t set "project_key" = t."project_key" from (select (old).*) p where t.name = 'item' and (t.data ->> 'kind') = 'message' and p.id::text = (t.data ->> 'id');
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message' and p.id::text = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'going_request_sources' = any(started)) then
update public.going_request_sources t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message' and p.id::text = t.item_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'item_person_mentions' = any(started)) then
update public.item_person_mentions t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (new).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'kept_delivery_expiries' = any(started)) then
update public.kept_delivery_expiries t set "project_key" = t."project_key" from (select (old).*) p where t.post_kind in ('message', 'broadcast') and p.id = t.post_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'message_block_state' = any(started)) then
update public.message_block_state t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_block_state' = any(started)) then
update public.message_block_state t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'message_blocks' = any(started)) then
update public.message_blocks t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_blocks' = any(started)) then
update public.message_blocks t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'message_send_request_keys' = any(started)) then
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'message_send_request_keys' = any(started)) then
update public.message_send_request_keys t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id::text = t.id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_items' = any(started)) then
update public.search_items t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'message' and p.id::text = t.id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (new).*) p where t.kind = 'message' and p.id = t.item_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'search_term_queue' = any(started)) then
update public.search_term_queue t set "project_key" = t."project_key" from (select (old).*) p where t.kind = 'message' and p.id = t.item_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'user_agent_thread_dismissed' = any(started)) then
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (new).*) p where p.id = t.message_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_agent_thread_dismissed' = any(started)) then
update public.user_agent_thread_dismissed t set "project_key" = t."project_key" from (select (old).*) p where p.id = t.message_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (new).*) p where t.kind = 'message' and p.id = t.thread_id;
end if;
if (new.id is distinct from old.id) and (started is null or 'user_threads' = any(started)) then
update public.user_threads t set "subject_project" = t."subject_project" from (select (old).*) p where t.kind = 'message' and p.id = t.thread_id;
end if;
if (new.project_key is distinct from old.project_key or new.owner is distinct from old.owner or new.parties is distinct from old.parties or new.target_project_keys is distinct from old.target_project_keys or new.target_owner_required is distinct from old.target_owner_required or new.target_parties is distinct from old.target_parties or new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (new).*) p where (t.suggested_kind = 'message' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.suggested_id collate "C" >= 'message/' || p.id::text and t.suggested_id collate "C" < 'message/' || p.id::text || '0');
end if;
if (new.id is distinct from old.id) and (started is null or 'write_suggestions' = any(started)) then
update public.write_suggestions t set "project_key" = t."project_key" from (select (old).*) p where (t.suggested_kind = 'message' and p.id::text = t.suggested_id) or (t.suggested_kind in ('block', 'comment_block', 'ask_block', 'message_block') and t.suggested_id like 'message/%' and p.id::text = split_part(split_part(t.suggested_id, '#', 1), '/', 2) and split_part(t.suggested_id, '#', 1) collate "C" >= 'message/' || p.id::text and split_part(t.suggested_id, '#', 1) collate "C" < 'message/' || p.id::text || '0' and t.suggested_id collate "C" >= 'message/' || p.id::text and t.suggested_id collate "C" < 'message/' || p.id::text || '0');
end if;
end if;
return null;
end
$$;
revoke all on function public.messages_row_security_propagate() from public;
=======
>>>>>>> origin/legion/i19-e812
