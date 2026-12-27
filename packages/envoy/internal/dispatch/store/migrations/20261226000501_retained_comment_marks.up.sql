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
