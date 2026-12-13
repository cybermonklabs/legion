-- 20261213074229_comment_list_marks.up.sql
--
-- A comment list's watermark (20261106020619) says that its list changed, not which comments did,
-- so every read after a change builds the whole list again: on an issue of three thousand
-- comments that reads every row, mention, delivery attempt and display tree from disk to change
-- one of them. This table says which: one row per comment per list, holding the watermark value
-- the comment's newest write raised the list to. A reader that kept the list as it stood at
-- watermark W reads the comments whose mark is past W, and nothing else (api's
-- comment_list_rows.go).
--
-- The mark is written by the same deferred triggers, in the same statement that raises the
-- watermark, so the two are one fact: the watermark row is locked by the upsert until the writing
-- transaction commits, the marks carry the values in the order their transactions commit, and a
-- reader sees a mark and the write it marks together or neither. A mark outlives its comment, so
-- a deleted comment reads as a mark with no row, which tells the reader to drop it; a comment
-- moved between lists marks both, so the list it left drops it too. No foreign key, for the
-- reason comment_watermarks has none: the triggers run at commit, after a delete of the comment or
-- its owner in the same transaction.
create table comment_list_marks (
  issue_key text,
  artifact_id uuid,
  comment_id uuid not null,
  seq bigint not null,
  constraint comment_list_marks_one_owner check ((issue_key is null) <> (artifact_id is null))
);
-- The unique indexes are what the upsert infers its conflict from; the seq indexes are what a
-- reader's range over one list reads.
create unique index comment_list_marks_issue_comment on comment_list_marks (issue_key, comment_id) where issue_key is not null;
create unique index comment_list_marks_artifact_comment on comment_list_marks (artifact_id, comment_id) where artifact_id is not null;
create index comment_list_marks_issue_seq on comment_list_marks (issue_key, seq) where issue_key is not null;
create index comment_list_marks_artifact_seq on comment_list_marks (artifact_id, seq) where artifact_id is not null;

-- comment_list_mark raises the watermark of one comment's list, as comment_watermark_bump does,
-- and marks the comment with the value it raised it to. A call naming no owner does nothing.
create function comment_list_mark(mark_issue_key text, mark_artifact_id uuid, mark_comment_id uuid) returns void
language plpgsql as $$
declare
  raised bigint;
begin
  if mark_issue_key is not null then
    insert into comment_watermarks (issue_key, seq) values (mark_issue_key, 1)
      on conflict (issue_key) where issue_key is not null
      do update set seq = comment_watermarks.seq + 1
      returning seq into raised;
    insert into comment_list_marks (issue_key, comment_id, seq) values (mark_issue_key, mark_comment_id, raised)
      on conflict (issue_key, comment_id) where issue_key is not null
      do update set seq = excluded.seq;
  elsif mark_artifact_id is not null then
    insert into comment_watermarks (artifact_id, seq) values (mark_artifact_id, 1)
      on conflict (artifact_id) where artifact_id is not null
      do update set seq = comment_watermarks.seq + 1
      returning seq into raised;
    insert into comment_list_marks (artifact_id, comment_id, seq) values (mark_artifact_id, mark_comment_id, raised)
      on conflict (artifact_id, comment_id) where artifact_id is not null
      do update set seq = excluded.seq;
  end if;
end $$;

-- The two trigger functions keep their triggers and their shape, and now mark the comment each
-- write is of as they raise its list.
create or replace function comments_watermark() returns trigger language plpgsql as $$
begin
  if tg_op <> 'INSERT' then
    perform comment_list_mark(old.issue_key, old.artifact_id, old.id);
  end if;
  if tg_op <> 'DELETE' then
    perform comment_list_mark(new.issue_key, new.artifact_id, new.id);
  end if;
  return null;
end $$;

create or replace function comment_side_table_watermark() returns trigger language plpgsql as $$
declare
  written uuid[] := array[]::uuid[];
  written_comment uuid;
  list record;
begin
  if tg_op <> 'INSERT' then
    written := written || old.comment_id;
  end if;
  if tg_op <> 'DELETE' then
    written := written || new.comment_id;
  end if;
  foreach written_comment in array written loop
    for list in select issue_key, artifact_id from comments where id = written_comment loop
      perform comment_list_mark(list.issue_key, list.artifact_id, written_comment);
    end loop;
  end loop;
  return null;
end $$;

-- A reader that kept a list at watermark W reads only the comments marked past W, so it holds only
-- while a watermark never goes back and a mark never goes away or down: a watermark set back lets
-- later writes land at values the reader already read past, and a mark deleted or lowered hides
-- the write it marked. Every write of the triggers raises a watermark by one and moves a mark up
-- to it, for the same owner and the same comment, and no code deletes a row of either table, so
-- these guards refuse every other update and every delete. They are ordinary triggers, as every
-- trigger of the store is: a restore that loads these tables with the triggers off, or writes them
-- under session_replication_role = replica, passes them, and the comment lists' stamp tells the
-- restore by the storage it leaves (api's commentListStamp).
create function comment_watermarks_guard() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    raise exception 'a comment list''s watermark is never deleted';
  end if;
  if new.seq <= old.seq or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id then
    raise exception 'a comment list''s watermark only rises, and keeps its list';
  end if;
  return new;
end $$;
create trigger comment_watermarks_guard before update or delete on comment_watermarks
  for each row execute function comment_watermarks_guard();

create function comment_list_marks_guard() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    raise exception 'a comment''s mark is never deleted';
  end if;
  if new.seq <= old.seq or new.issue_key is distinct from old.issue_key or new.artifact_id is distinct from old.artifact_id
      or new.comment_id <> old.comment_id then
    raise exception 'a comment''s mark only rises, and keeps its list and its comment';
  end if;
  return new;
end $$;
create trigger comment_list_marks_guard before update or delete on comment_list_marks
  for each row execute function comment_list_marks_guard();
