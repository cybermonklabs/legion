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
declare t public.search_term_queue; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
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
    with source_rows as materialized (
      select p.owner, p.parties, p.subject_project
      from public.artifacts p
      where (p.id = t.artifact_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), coalesce(source_home_7.present, false), source_home_7.project, source_home_7.owner, source_home_7.parties
      into source_1_present, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_7 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.subject_project from public.artifacts p where (p.id = t.artifact_id) order by p.id) select (select count(*) <> 0 from source_rows), coalesce(source_home_7.present, false), source_home_7.project, source_home_7.owner, source_home_7.parties into source_1_present, source_fact_7_present, source_fact_7_project, source_fact_7_owner, source_fact_7_parties from (values (0)) one left join lateral (select true as present, (p.subject_project)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_7 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind)) then
if (t.kind = 'ask') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.asks p
      where (p.id = t.item_id)
      order by p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_4.present, false), source_home_4.project, source_home_4.owner, source_home_4.parties
      into source_2_present, source_fact_1_values, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_4 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.asks p where (p.id = t.item_id) order by p.id) select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_4.present, false), source_home_4.project, source_home_4.owner, source_home_4.parties into source_2_present, source_fact_1_values, source_fact_4_present, source_fact_4_project, source_fact_4_owner, source_fact_4_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_4 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind)) then
if (t.kind = 'comment') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.comments p
      where (p.id = t.item_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties
      into source_3_present, source_fact_0_values, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.comments p where (p.id = t.item_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_3.present, false), source_home_3.project, source_home_3.owner, source_home_3.parties into source_3_present, source_fact_0_values, source_fact_3_present, source_fact_3_project, source_fact_3_owner, source_fact_3_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_3 on true;
  end if;
end if;
end if;
if (true) or (tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind)) then
if (t.kind = 'message') then
  if tg_op = 'INSERT' or replacing or copy_replacing or (new.item_id is distinct from old.item_id or new.kind is distinct from old.kind) then
    with source_rows as materialized (
      select p.owner, p.parties, p.project_key, p.reader_person
      from public.messages p
      where (p.id = t.item_id)
      order by p.created_at, p.id
      for key share
    )
    select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_5.present, false), source_home_5.project, source_home_5.owner, source_home_5.parties
      into source_4_present, source_fact_2_values, source_fact_5_present, source_fact_5_project, source_fact_5_owner, source_fact_5_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_5 on true;
  else
    with source_rows as materialized (select p.owner, p.parties, p.project_key, p.reader_person from public.messages p where (p.id = t.item_id) order by p.created_at, p.id) select (select count(*) <> 0 from source_rows), array(select (p.reader_person)::text from source_rows p where p.reader_person is not null), coalesce(source_home_5.present, false), source_home_5.project, source_home_5.owner, source_home_5.parties into source_4_present, source_fact_2_values, source_fact_5_present, source_fact_5_project, source_fact_5_owner, source_fact_5_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (p.owner)::text as owner, (p.parties)::text[] as parties from source_rows p order by project limit 1) source_home_5 on true;
  end if;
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
declare t public.search_coverage_issues; k record; recorded_writer record; replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;
source_0_present boolean := false;
source_fact_0_present boolean := false; source_fact_0_project text; source_fact_0_owner text; source_fact_0_parties text[];

begin
if tg_op = 'UPDATE' then replacing := (new.key is distinct from old.key); copy_replacing := false; was_unfilled := old.project_key is null; end if;
t := new;
t := new;
if true then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
if tg_op = 'INSERT' or was_unfilled or replacing then
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
else
select * into k from (select home.project as key_project_key from (values (0)) one left join lateral (
		select * from (select 0 as place, (source_fact_0_project)::text as project, (source_fact_0_owner)::text as owner, (source_fact_0_parties)::text[] as parties where source_fact_0_present) homes
		order by homes.place, homes.project limit 1) home on true) expected;
end if;
new.project_key := k.key_project_key;
return new;
end
$$;
revoke all on function public.search_coverage_issues_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update of "key", "project_key" on public.search_coverage_issues for each row execute function public.search_coverage_issues_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.search_coverage_issues for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.search_coverage_issues_row_security_stamp();
