-- Retained search vectors keep independently captured source protection; coverage refreshes serialize without absent-issue placeholders.
set local lock_timeout = '500ms';

alter table public.search_term_queue
  add column if not exists target_project_keys text[],
  add column if not exists target_owner_required boolean,
  add column if not exists target_parties text[],
  add column if not exists copied_project_keys text[],
  add column if not exists copied_owner_required boolean,
  add column if not exists copied_parties text[],
  add column if not exists reader_person text,
  add column if not exists copied_reader_people text[];

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (target_project_keys, target_owner_required, target_parties,
      copied_project_keys, copied_owner_required, copied_parties, copied_reader_people)
      on public.search_term_queue to dispatch_reader;
  end if;
end
$$;

create table public.search_term_queue_sources (
  id bigint primary key,
  xid xid8 not null,
  kind text not null,
  issue_key text,
  artifact_id uuid,
  item_id uuid,
  old_search tsvector,
  source_before jsonb,
  source_after jsonb
);
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, xid, kind, issue_key, artifact_id, item_id, old_search, source_before, source_after)
      on public.search_term_queue_sources to dispatch_reader;
  end if;
end
$$;
alter table public.search_term_queue_sources enable row level security;
create policy dispatch_row_security on public.search_term_queue_sources to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.search_term_queue_sources using (not (select public.dispatch_request_role()));
revoke all on public.search_term_queue_sources from public, dispatch_app;

create function public.dispatch_search_term_source_keys(source jsonb) returns jsonb
language sql immutable set search_path = pg_catalog, public, pg_temp as $$
  select case when source is null then null else jsonb_build_object(
    'project_key', case when source ? 'subject_project' then source -> 'subject_project' else source -> 'project_key' end,
    'owner', source -> 'owner',
    'parties', source -> 'parties',
    'target_project_keys', case when source ? 'target_project_keys' then source -> 'target_project_keys' else '[]'::jsonb end,
    'target_owner_required', case when source ? 'target_owner_required' then source -> 'target_owner_required' else 'false'::jsonb end,
    'target_parties', case when source ? 'target_parties' then source -> 'target_parties' else '[]'::jsonb end,
    'reader_person', source -> 'reader_person') end
$$;
revoke all on function public.dispatch_search_term_source_keys(jsonb) from public;

create function public.dispatch_search_term_protection(before_source jsonb, after_source jsonb) returns jsonb
language sql immutable set search_path = pg_catalog, public, pg_temp as $$
  with source as (
    select v.at, p.* from (values (0, before_source), (1, after_source)) v(at, protection)
    cross join lateral jsonb_to_record(v.protection) as p(project_key text, owner text, parties text[],
      target_project_keys text[], target_owner_required boolean, target_parties text[], reader_person text)
    where v.protection is not null
  ), home as (
    select * from source order by at desc limit 1
  ), required_owners as (
    select target_parties as parties from source where target_owner_required
    union all
    select parties from source where at = 0 and after_source is not null and project_key is null
  )
  select jsonb_build_object('project_key', h.project_key, 'owner', h.owner, 'parties', h.parties,
    'target_project_keys', case when exists (select from source where target_project_keys is null) then null::text[] else
      array(select distinct project from (
        select unnest(s.target_project_keys) as project from source s
        union all
        select s.project_key from source s where s.at = 0 and s.project_key is distinct from h.project_key
      ) targets where project is not null and project <> '' order by project) end,
    'target_owner_required', case when exists (select from source where target_owner_required is null) then null::boolean else
      exists (select from required_owners) end,
    'target_parties', case when exists (select from source where target_parties is null) then null::text[] else
      array(select person from (select distinct unnest(parties) as person from required_owners) candidates
        where not exists (select from required_owners r where not coalesce(candidates.person = any(r.parties), false)) order by person) end,
    'reader_person', (select case when count(distinct reader_person) > 1 then '' else min(reader_person) end from source))
  from home h
$$;
revoke all on function public.dispatch_search_term_protection(jsonb, jsonb) from public;

create function public.dispatch_search_term_protection_complete(before_source jsonb, after_source jsonb) returns boolean
language sql immutable set search_path = pg_catalog, public, pg_temp as $$
  select (before_source is not null or after_source is not null) and not exists (
    select from (values (before_source), (after_source)) v(protection)
    cross join lateral jsonb_to_record(v.protection) as p(project_key text, owner text, parties text[],
      target_project_keys text[], target_owner_required boolean, target_parties text[], reader_person text)
    where v.protection is not null and (
      num_nonnulls(p.project_key, p.owner) <> 1
      or p.project_key = '' or p.owner = ''
      or (p.project_key is not null and p.parties is not null)
      or (p.owner is not null and p.parties is null)
      or p.target_project_keys is null or p.target_owner_required is null or p.target_parties is null
      or array_position(p.target_project_keys, null) is not null or '' = any(p.target_project_keys)))
$$;
revoke all on function public.dispatch_search_term_protection_complete(jsonb, jsonb) from public;

create function public.dispatch_search_term_enqueue(p_kind text, p_issue text, p_artifact uuid, p_item uuid,
  p_previous tsvector, p_before jsonb, p_after jsonb) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  queued_id bigint;
  written_xid xid8;
begin
  queued_id := nextval(pg_get_serial_sequence('public.search_term_queue', 'id'));
  written_xid := pg_current_xact_id();
  insert into public.search_term_queue_sources (id, xid, kind, issue_key, artifact_id, item_id, old_search, source_before, source_after)
    values (queued_id, written_xid, p_kind, p_issue, p_artifact, p_item, p_previous,
      public.dispatch_search_term_source_keys(p_before), public.dispatch_search_term_source_keys(p_after));
  insert into public.search_term_queue (id, xid, kind, issue_key, artifact_id, item_id, old_search)
    values (queued_id, written_xid, p_kind, p_issue, p_artifact, p_item, p_previous);
end $$;
revoke all on function public.dispatch_search_term_enqueue(text, text, uuid, uuid, tsvector, jsonb, jsonb) from public;

create function public.dispatch_search_term_capture_live(queued public.search_term_queue) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  source jsonb;
  source_xmin text;
begin
  if exists (select from public.search_term_queue_sources s where s.id = queued.id) then return; end if;
  case queued.kind
    when 'issue' then
      select to_jsonb(i), i.xmin::text into source, source_xmin from public.issues i where i.key = queued.issue_key for share skip locked;
    when 'document' then
      select to_jsonb(d), d.xmin::text into source, source_xmin from public.document_search d where d.artifact_id = queued.artifact_id for share skip locked;
    when 'comment' then
      select to_jsonb(c), c.xmin::text into source, source_xmin from public.comments c where c.id = queued.item_id
        and c.issue_key is not distinct from queued.issue_key and c.artifact_id is not distinct from queued.artifact_id for share skip locked;
    when 'ask' then
      select to_jsonb(a), a.xmin::text into source, source_xmin from public.asks a where a.id = queued.item_id
        and a.issue_key is not distinct from queued.issue_key
        and coalesce(a.artifact_id, a.block_artifact_id) is not distinct from queued.artifact_id for share skip locked;
    when 'message' then
      select to_jsonb(m), m.xmin::text into source, source_xmin from public.messages m where m.id = queued.item_id
        and m.issue_key is not distinct from queued.issue_key for share skip locked;
    else return;
  end case;
  if source is null then return; end if;
  if source_xmin::numeric <> mod(queued.xid::text::numeric, 4294967296::numeric) then return; end if;
  if queued.old_search is not null and queued.old_search is distinct from coalesce((source ->> 'search')::tsvector, ''::tsvector) then return; end if;
  insert into public.search_term_queue_sources (id, xid, kind, issue_key, artifact_id, item_id, old_search, source_before, source_after)
    values (queued.id, queued.xid, queued.kind, queued.issue_key, queued.artifact_id, queued.item_id, queued.old_search,
      case when queued.old_search is not null then public.dispatch_search_term_source_keys(source) end,
      public.dispatch_search_term_source_keys(source));
end $$;
revoke all on function public.dispatch_search_term_capture_live(public.search_term_queue) from public;

create function public.dispatch_search_term_fill(first_place tid, past_place tid) returns bigint
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  held record;
  queued public.search_term_queue;
  protection record;
  had_source boolean;
  has_source boolean;
  changed bigint := 0;
begin
  for held in select q.ctid as row_place, q.id from public.search_term_queue q
    where q.ctid >= first_place and q.ctid < past_place
  loop
    select q.* into queued from public.search_term_queue q where q.id = held.id for update;
    if not found then continue; end if;
    select exists (select from public.search_term_queue_sources s where s.id = queued.id) into had_source;
    perform public.dispatch_search_term_capture_live(queued);
    select p.* into protection
      from public.search_term_queue_sources s
      cross join lateral jsonb_to_record(public.dispatch_search_term_protection(s.source_before, s.source_after))
        as p(project_key text, owner text, parties text[], target_project_keys text[], target_owner_required boolean,
          target_parties text[], reader_person text)
      where s.id = queued.id and s.xid = queued.xid and s.kind = queued.kind
        and s.issue_key is not distinct from queued.issue_key and s.artifact_id is not distinct from queued.artifact_id
        and s.item_id is not distinct from queued.item_id and s.old_search is not distinct from queued.old_search;
    has_source := found;
    if not has_source then continue; end if;
    if not had_source or (queued.project_key, queued.owner, queued.parties, queued.target_project_keys,
      queued.target_owner_required, queued.target_parties, queued.reader_person)
      is distinct from (protection.project_key, protection.owner, protection.parties, protection.target_project_keys,
        protection.target_owner_required, protection.target_parties, protection.reader_person) then
      update public.search_term_queue q set project_key = q.project_key where q.id = queued.id;
      changed := changed + 1;
    end if;
  end loop;
  return changed;
end $$;
revoke all on function public.dispatch_search_term_fill(tid, tid) from public;

create function public.dispatch_search_term_source_drain() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  delete from public.search_term_queue_sources s where s.id = old.id;
  return null;
end $$;
revoke all on function public.dispatch_search_term_source_drain() from public;
create trigger search_term_queue_source_drain after delete on public.search_term_queue
  for each row execute function public.dispatch_search_term_source_drain();
alter table public.search_term_queue enable always trigger search_term_queue_source_drain;

create function public.dispatch_search_term_source_truncate() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  delete from public.search_term_queue_sources;
  return null;
end $$;
revoke all on function public.dispatch_search_term_source_truncate() from public;
create trigger search_term_queue_source_truncate after truncate on public.search_term_queue
  for each statement execute function public.dispatch_search_term_source_truncate();
alter table public.search_term_queue enable always trigger search_term_queue_source_truncate;

create or replace function public.asks_search_term_queue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare previous tsvector; before_source jsonb;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); before_source := to_jsonb(old); end if;
  if tg_op = 'DELETE' then
    if tg_when = 'AFTER' then return null; end if;
    perform public.dispatch_search_term_enqueue('ask', old.issue_key, coalesce(old.artifact_id, old.block_artifact_id), old.id, previous, before_source, null);
    return old;
  end if;
  perform public.dispatch_search_term_enqueue('ask', new.issue_key, coalesce(new.artifact_id, new.block_artifact_id), new.id, previous, before_source, to_jsonb(new));
  return null;
end $$;
revoke all on function public.asks_search_term_queue() from public;

create or replace function public.comments_search_term_queue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare previous tsvector; before_source jsonb;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); before_source := to_jsonb(old); end if;
  if tg_op = 'DELETE' then
    if tg_when = 'AFTER' then return null; end if;
    perform public.dispatch_search_term_enqueue('comment', old.issue_key, old.artifact_id, old.id, previous, before_source, null);
    return old;
  end if;
  perform public.dispatch_search_term_enqueue('comment', new.issue_key, new.artifact_id, new.id, previous, before_source, to_jsonb(new));
  return null;
end $$;
revoke all on function public.comments_search_term_queue() from public;

create or replace function public.issues_search_term_queue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare previous tsvector; before_source jsonb;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); before_source := to_jsonb(old); end if;
  if tg_op = 'DELETE' then
    if tg_when = 'AFTER' then return null; end if;
    perform public.dispatch_search_term_enqueue('issue', old.key, null, null, previous, before_source, null);
    return old;
  end if;
  perform public.dispatch_search_term_enqueue('issue', new.key, null, null, previous, before_source, to_jsonb(new));
  return null;
end $$;
revoke all on function public.issues_search_term_queue() from public;

create or replace function public.messages_search_term_queue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare previous tsvector; before_source jsonb;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); before_source := to_jsonb(old); end if;
  if tg_op = 'DELETE' then
    if tg_when = 'AFTER' then return null; end if;
    perform public.dispatch_search_term_enqueue('message', old.issue_key, null, old.id, previous, before_source, null);
    return old;
  end if;
  perform public.dispatch_search_term_enqueue('message', new.issue_key, null, new.id, previous, before_source, to_jsonb(new));
  return null;
end $$;
revoke all on function public.messages_search_term_queue() from public;

create or replace function public.document_search_term_queue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare previous tsvector; before_source jsonb;
begin
  if tg_op <> 'INSERT' then previous := coalesce(old.search, ''::tsvector); before_source := to_jsonb(old); end if;
  perform public.dispatch_search_term_enqueue('document', null, new.artifact_id, null, previous, before_source, to_jsonb(new));
  return null;
end $$;
revoke all on function public.document_search_term_queue() from public;

create trigger asks_search_term_queue_delete before delete on public.asks
  for each row execute function public.asks_search_term_queue();
create trigger comments_search_term_queue_delete before delete on public.comments
  for each row execute function public.comments_search_term_queue();
create trigger issues_search_term_queue_delete before delete on public.issues
  for each row execute function public.issues_search_term_queue();
create trigger messages_search_term_queue_delete before delete on public.messages
  for each row execute function public.messages_search_term_queue();

create or replace function public.search_term_queue_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  t public.search_term_queue;
  k record;
begin
  if tg_op = 'UPDATE' then
    if (new.id, new.xid, new.kind, new.issue_key, new.artifact_id, new.item_id, new.old_search)
      is distinct from (old.id, old.xid, old.kind, old.issue_key, old.artifact_id, old.item_id, old.old_search) then
      raise exception 'queued search source identity is immutable' using errcode = 'check_violation';
    end if;
  end if;
  perform public.dispatch_search_term_capture_live(new);
  t := new;
  select * into k from (select p.project_key as key_project_key, p.owner as key_owner, p.parties as key_parties,
		p.target_project_keys as key_target_project_keys, p.target_owner_required as key_target_owner_required,
		p.target_parties as key_target_parties, p.reader_person as key_reader_person
		from public.search_term_queue_sources s
		cross join lateral jsonb_to_record(public.dispatch_search_term_protection(s.source_before, s.source_after))
			as p(project_key text, owner text, parties text[], target_project_keys text[], target_owner_required boolean,
				target_parties text[], reader_person text)
		where s.id = t.id and s.xid = t.xid and s.kind = t.kind
		and s.issue_key is not distinct from t.issue_key
		and s.artifact_id is not distinct from t.artifact_id
		and s.item_id is not distinct from t.item_id
		and s.old_search is not distinct from t.old_search) expected;
  if not found then
    if tg_op = 'INSERT' then
      raise exception 'the actual source of search_term_queue is missing' using errcode = 'foreign_key_violation';
    end if;
    return old;
  end if;
  new.project_key := k.key_project_key;
  new.owner := k.key_owner;
  new.parties := k.key_parties;
  new.target_project_keys := k.key_target_project_keys;
  new.target_owner_required := k.key_target_owner_required;
  new.target_parties := k.key_target_parties;
  new.reader_person := k.key_reader_person;
  new.copied_project_keys := k.key_target_project_keys;
  new.copied_owner_required := k.key_target_owner_required;
  new.copied_parties := k.key_target_parties;
  new.copied_reader_people := case when k.key_reader_person is null then '{}'::text[] else array[k.key_reader_person] end;
  return new;
end $$;
revoke all on function public.search_term_queue_row_security_stamp() from public;
drop trigger if exists zz_row_security_stamp_unfilled on public.search_term_queue;
create or replace trigger zz_row_security_stamp before insert or update on public.search_term_queue
  for each row execute function public.search_term_queue_row_security_stamp();
alter table public.search_term_queue enable trigger zz_row_security_stamp;
drop policy if exists dispatch_row_security on public.search_term_queue;
create policy dispatch_row_security on public.search_term_queue to dispatch_app using (((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and ("project_key" is not null or "owner" is not null) and "target_project_keys" is not null and "target_owner_required" is not null and "target_parties" is not null) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open()))))) with check (((("project_key" = any(((select public.dispatch_viewer_projects()))::text[]) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))) and ("reader_person" is null or ('person:' || "reader_person") = any(((select public.dispatch_viewer_parties()))::text[]))) and ("project_key" is not null or "owner" is not null) and "target_project_keys" is not null and "target_owner_required" is not null and "target_parties" is not null) and (("target_project_keys" <@ ((select public.dispatch_viewer_projects()))::text[]) or ("target_project_keys" is null and ((select public.dispatch_viewer_open())))) and ((not "target_owner_required" or ((select public.dispatch_viewer_open())) or "target_parties" && ((select public.dispatch_viewer_parties()))::text[]) or ("target_owner_required" is null and ((select public.dispatch_viewer_open())))));
create or replace function public.search_coverage_issue_refresh(p_key text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('search-coverage-issue'), pg_catalog.hashtext(p_key));
  loop
    perform 1 from public.search_coverage_issues where key = p_key for update;
    exit when found;
    insert into public.search_coverage_issues (key, has_text, matched, model, dead, waited_since, inputs)
      select i.key, false, false, '', false, pg_catalog.now(), '' from public.issues i where i.key = p_key
      on conflict (key) do nothing;
    if not found then
      perform 1 from public.issues where key = p_key;
      if not found then return; end if;
    end if;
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
        select v.id, v.xmin from public.artifact_versions v
        where v.artifact_id = (select a.id from public.artifacts a where a.issue_key = i.key and a.is_primary)
        order by v.number desc limit 1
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
revoke all on function public.search_coverage_issue_refresh(text) from public;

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
if (true) or (tg_op = 'INSERT' or replacing) then
if true then
  with source_rows as materialized (select p.project_key from public.issues p where (p.key = t.key) order by p.key) select (select count(*) <> 0 from source_rows), coalesce(source_home_0.present, false), source_home_0.project, source_home_0.owner, source_home_0.parties into source_0_present, source_fact_0_present, source_fact_0_project, source_fact_0_owner, source_fact_0_parties from (values (0)) one left join lateral (select true as present, (p.project_key)::text as project, (null::text)::text as owner, (null::text[])::text[] as parties from source_rows p order by project limit 1) source_home_0 on true;
end if;
end if;
if (tg_op = 'INSERT' or replacing) and (t.key is not null) and not source_0_present then
  raise exception 'the named parent of search_coverage_issues is missing' using errcode = 'foreign_key_violation';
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
