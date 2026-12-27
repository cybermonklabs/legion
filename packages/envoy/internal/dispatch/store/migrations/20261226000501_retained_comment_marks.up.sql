-- Comment-list invalidations retain actual comment and deleted-list protection without changing their deferred sequence.
set local lock_timeout = '500ms';

create table public.comment_list_mark_sources (
  issue_key text,
  artifact_id uuid,
  comment_id uuid not null,
  project_key text,
  owner text,
  parties text[],
  target_project_keys text[],
  target_owner_required boolean,
  target_parties text[],
  reader_person text
);
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (issue_key, artifact_id, comment_id, project_key, owner, parties,
      target_project_keys, target_owner_required, target_parties, reader_person)
      on public.comment_list_mark_sources to dispatch_reader;
  end if;
end
$$;
create unique index comment_list_mark_sources_issue_comment on public.comment_list_mark_sources (issue_key, comment_id) where issue_key is not null;
create unique index comment_list_mark_sources_artifact_comment on public.comment_list_mark_sources (artifact_id, comment_id) where artifact_id is not null;
alter table public.comment_list_mark_sources enable row level security;
create policy dispatch_row_security on public.comment_list_mark_sources to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.comment_list_mark_sources using (not (select public.dispatch_request_role()));

create table public.comment_list_mark_scopes (
  issue_key text,
  artifact_id uuid,
  project_key text,
  owner text,
  parties text[]
);
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (issue_key, artifact_id, project_key, owner, parties)
      on public.comment_list_mark_scopes to dispatch_reader;
  end if;
end
$$;
create unique index comment_list_mark_scopes_issue on public.comment_list_mark_scopes (issue_key) where issue_key is not null;
create unique index comment_list_mark_scopes_artifact on public.comment_list_mark_scopes (artifact_id) where artifact_id is not null;
alter table public.comment_list_mark_scopes enable row level security;
create policy dispatch_row_security on public.comment_list_mark_scopes to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.comment_list_mark_scopes using (not (select public.dispatch_request_role()));

create function public.comment_list_mark_source_save(source public.comments) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if source.issue_key is not null then
    insert into public.comment_list_mark_sources as s
      (issue_key, comment_id, project_key, owner, parties, target_project_keys, target_owner_required, target_parties, reader_person)
    values (source.issue_key, source.id, source.project_key, source.owner, source.parties, source.target_project_keys,
      source.target_owner_required, source.target_parties, source.reader_person)
    on conflict (issue_key, comment_id) where issue_key is not null do update set
      project_key = excluded.project_key, owner = excluded.owner, parties = excluded.parties,
      target_project_keys = excluded.target_project_keys, target_owner_required = excluded.target_owner_required,
      target_parties = excluded.target_parties, reader_person = excluded.reader_person;
  elsif source.artifact_id is not null then
    insert into public.comment_list_mark_sources as s
      (artifact_id, comment_id, project_key, owner, parties, target_project_keys, target_owner_required, target_parties, reader_person)
    values (source.artifact_id, source.id, source.project_key, source.owner, source.parties, source.target_project_keys,
      source.target_owner_required, source.target_parties, source.reader_person)
    on conflict (artifact_id, comment_id) where artifact_id is not null do update set
      project_key = excluded.project_key, owner = excluded.owner, parties = excluded.parties,
      target_project_keys = excluded.target_project_keys, target_owner_required = excluded.target_owner_required,
      target_parties = excluded.target_parties, reader_person = excluded.reader_person;
  end if;
end
$$;
revoke all on function public.comment_list_mark_source_save(public.comments) from public;

create function public.comment_list_mark_source_capture() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_when = 'BEFORE' then
    if tg_op = 'DELETE' then
      perform public.comment_list_mark_source_save(old);
      return old;
    end if;
    if old.issue_key is distinct from new.issue_key or old.artifact_id is distinct from new.artifact_id then
      perform public.comment_list_mark_source_save(old);
    end if;
    return new;
  end if;
  perform public.comment_list_mark_source_save(new);
  update public.comment_list_marks m set project_key = m.project_key
    where m.comment_id = new.id and (m.issue_key = new.issue_key or m.artifact_id = new.artifact_id);
  return null;
end
$$;
revoke all on function public.comment_list_mark_source_capture() from public;
create trigger comment_list_mark_source_before before update or delete on public.comments
  for each row execute function public.comment_list_mark_source_capture();
create trigger zzz_comment_list_mark_source_after after insert or update on public.comments
  for each row execute function public.comment_list_mark_source_capture();
alter table public.comments enable always trigger comment_list_mark_source_before;
alter table public.comments enable always trigger zzz_comment_list_mark_source_after;

create function public.comment_list_mark_scope_capture() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_table_name = 'issues' then
    if exists (select from public.comment_watermarks w where w.issue_key = old.key)
      or exists (select from public.comment_list_mark_sources s where s.issue_key = old.key) then
      insert into public.comment_list_mark_scopes as s (issue_key, project_key)
        values (old.key, old.project_key)
        on conflict (issue_key) where issue_key is not null do update set
          project_key = excluded.project_key, owner = null, parties = null;
    end if;
  else
    if exists (select from public.comment_watermarks w where w.artifact_id = old.id)
      or exists (select from public.comment_list_mark_sources s where s.artifact_id = old.id) then
      insert into public.comment_list_mark_scopes as s (artifact_id, project_key, owner, parties)
        values (old.id, old.subject_project, old.owner, old.parties)
        on conflict (artifact_id) where artifact_id is not null do update set
          project_key = excluded.project_key, owner = excluded.owner, parties = excluded.parties;
    end if;
  end if;
  return old;
end
$$;
revoke all on function public.comment_list_mark_scope_capture() from public;
create trigger comment_list_mark_scope_before before delete on public.issues
  for each row execute function public.comment_list_mark_scope_capture();
create trigger comment_list_mark_scope_before before delete on public.artifacts
  for each row execute function public.comment_list_mark_scope_capture();
alter table public.issues enable always trigger comment_list_mark_scope_before;
alter table public.artifacts enable always trigger comment_list_mark_scope_before;

create or replace function public.comment_list_marks_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.comment_list_marks; k record;
begin
  t := new;
  select s.project_key as key_project_key, s.owner as key_owner, s.parties as key_parties,
    s.target_project_keys as key_target_project_keys, s.target_owner_required as key_target_owner_required,
    s.target_parties as key_target_parties, s.reader_person as key_reader_person into k
  from public.comment_list_mark_sources s where s.comment_id = t.comment_id
    and (s.issue_key = t.issue_key or s.artifact_id = t.artifact_id);
  if not found then
    if tg_op = 'INSERT' then
      raise exception 'the retained source of comment_list_marks is missing' using errcode = 'foreign_key_violation';
    end if;
    new.project_key := old.project_key;
    new.owner := old.owner;
    new.parties := old.parties;
    new.target_project_keys := old.target_project_keys;
    new.target_owner_required := old.target_owner_required;
    new.target_parties := old.target_parties;
    new.reader_person := old.reader_person;
    new.copied_project_keys := old.copied_project_keys;
    new.copied_owner_required := old.copied_owner_required;
    new.copied_parties := old.copied_parties;
    new.copied_reader_people := old.copied_reader_people;
    return new;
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
  new.copied_reader_people := array_remove(array[k.key_reader_person], null);
  return new;
end
$$;
revoke all on function public.comment_list_marks_row_security_stamp() from public;
drop trigger if exists zz_row_security_stamp_unfilled on public.comment_list_marks;
create or replace trigger zz_row_security_stamp before insert or update on public.comment_list_marks
  for each row execute function public.comment_list_marks_row_security_stamp();

create or replace function public.comment_watermarks_row_security_stamp() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare t public.comment_watermarks; k record;
begin
  t := new;
  select project_key as key_project_key, owner as key_owner, parties as key_parties into k from (
    select 0 as priority, i.project_key, null::text as owner, null::text[] as parties
      from public.issues i where i.key = t.issue_key
    union all
    select 0, a.subject_project, a.owner, a.parties from public.artifacts a where a.id = t.artifact_id
    union all
    select 1, s.project_key, s.owner, s.parties from public.comment_list_mark_scopes s
      where (s.issue_key = t.issue_key or s.artifact_id = t.artifact_id)
        and not exists (select from public.issues i where i.key = t.issue_key)
        and not exists (select from public.artifacts a where a.id = t.artifact_id)
  ) scopes order by priority limit 1;
  new.project_key := k.key_project_key;
  new.owner := k.key_owner;
  new.parties := k.key_parties;
  return new;
end
$$;
revoke all on function public.comment_watermarks_row_security_stamp() from public;
drop trigger if exists zz_row_security_stamp_unfilled on public.comment_watermarks;
create or replace trigger zz_row_security_stamp before insert or update on public.comment_watermarks
  for each row execute function public.comment_watermarks_row_security_stamp();

create or replace function public.comment_list_mark(mark_issue_key text, mark_artifact_id uuid, mark_comment_id uuid) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  raised bigint;
  source public.comments;
begin
  if mark_issue_key is null and mark_artifact_id is null then return; end if;
  select c.* into source from public.comments c where c.id = mark_comment_id
    and (c.issue_key = mark_issue_key or c.artifact_id = mark_artifact_id) for share;
  if found then perform public.comment_list_mark_source_save(source); end if;
  if not exists (select from public.comment_list_mark_sources s where s.comment_id = mark_comment_id
    and (s.issue_key = mark_issue_key or s.artifact_id = mark_artifact_id)) then
    raise exception 'the retained source of comment_list_marks is missing' using errcode = 'foreign_key_violation';
  end if;
  if mark_issue_key is not null then
    insert into public.comment_watermarks as w (issue_key, seq)
      values (mark_issue_key, coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.issue_key = mark_issue_key), 0) + 1)
      on conflict (issue_key) where issue_key is not null
      do update set seq = greatest(w.seq,
        coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.issue_key = mark_issue_key), 0)) + 1
      returning w.seq into raised;
    insert into public.comment_list_marks (issue_key, comment_id, seq) values (mark_issue_key, mark_comment_id, raised)
      on conflict (issue_key, comment_id) where issue_key is not null do update set seq = excluded.seq;
  elsif mark_artifact_id is not null then
    insert into public.comment_watermarks as w (artifact_id, seq)
      values (mark_artifact_id, coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.artifact_id = mark_artifact_id), 0) + 1)
      on conflict (artifact_id) where artifact_id is not null
      do update set seq = greatest(w.seq,
        coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.artifact_id = mark_artifact_id), 0)) + 1
      returning w.seq into raised;
    insert into public.comment_list_marks (artifact_id, comment_id, seq) values (mark_artifact_id, mark_comment_id, raised)
      on conflict (artifact_id, comment_id) where artifact_id is not null do update set seq = excluded.seq;
  end if;
end
$$;
revoke all on function public.comment_list_mark(text, uuid, uuid) from public;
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
