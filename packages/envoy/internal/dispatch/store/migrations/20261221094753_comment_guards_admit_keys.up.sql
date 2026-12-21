create or replace function public.comment_watermarks_guard() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    raise exception 'a comment list''s watermark is never deleted';
  end if;
  if (new.seq, new.issue_key, new.artifact_id) is not distinct from (old.seq, old.issue_key, old.artifact_id)
    and (new.project_key, new.owner, new.parties) is distinct from (old.project_key, old.owner, old.parties) then
    return new;
  end if;
  if new.seq <= old.seq or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id then
    raise exception 'a comment list''s watermark only rises, and keeps its list';
  end if;
  return new;
end $$;

create or replace function public.comment_list_marks_guard() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    raise exception 'a comment''s mark is never deleted';
  end if;
  if (new.seq, new.issue_key, new.artifact_id, new.comment_id)
    is not distinct from (old.seq, old.issue_key, old.artifact_id, old.comment_id)
    and (new.project_key, new.owner, new.parties) is distinct from (old.project_key, old.owner, old.parties) then
    return new;
  end if;
  if new.seq <= old.seq or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id
      or new.comment_id <> old.comment_id then
    raise exception 'a comment''s mark only rises, and keeps its list and its comment';
  end if;
  return new;
end $$;

create or replace function public.comments_watermark() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' and (new.project_key, new.owner, new.parties) is distinct from (old.project_key, old.owner, old.parties) then
    new.project_key := old.project_key;
    new.owner := old.owner;
    new.parties := old.parties;
    if new is not distinct from old then return null; end if;
  end if;
  if tg_op <> 'INSERT' then
    perform public.comment_list_mark(old.issue_key, old.artifact_id, old.id);
  end if;
  if tg_op <> 'DELETE' then
    perform public.comment_list_mark(new.issue_key, new.artifact_id, new.id);
  end if;
  return null;
end $$;

create or replace function public.comment_side_table_watermark() returns trigger language plpgsql as $$
declare
  written uuid[] := array[]::uuid[];
  written_comment uuid;
  list record;
begin
  if tg_op = 'UPDATE' and (new.project_key, new.owner, new.parties) is distinct from (old.project_key, old.owner, old.parties) then
    new.project_key := old.project_key;
    new.owner := old.owner;
    new.parties := old.parties;
    if new is not distinct from old then return null; end if;
  end if;
  if tg_op <> 'INSERT' then
    written := written || old.comment_id;
  end if;
  if tg_op <> 'DELETE' then
    written := written || new.comment_id;
  end if;
  foreach written_comment in array written loop
    for list in select c.issue_key, c.artifact_id from public.comments c where c.id = written_comment loop
      perform public.comment_list_mark(list.issue_key, list.artifact_id, written_comment);
    end loop;
  end loop;
  return null;
end $$;
