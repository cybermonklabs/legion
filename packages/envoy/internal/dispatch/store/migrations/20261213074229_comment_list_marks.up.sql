-- 20261213074229_comment_list_marks.up.sql
-- replaces: 20261213074229_comment_list_marks.up.sql sha256:fb60de8785ce74bb87c05b0b24bf54233ab143c64ac2a89b23f231b58b8114f2
-- replaces: 20261213074229_comment_list_marks.up.sql sha256:17dec6245a16056c8707b5f221b9258e70176a7068856eb7a375e3c687bc06b1
-- replaces: 20261213074229_comment_list_marks.up.sql sha256:6f744682940eee0d341698ab5e26c234697955a195afe981a25f05502f74c8ac
--
-- A comment list's watermark (20261106020619) says that its list changed, not which comments did,
-- so before this table each read after a change built the whole list again: on an issue of three
-- thousand comments that read every row, mention, delivery attempt and display tree from disk to
-- change one of them. This table says which: one row per comment per list, holding the watermark
-- value the comment's newest write raised the list to. A reader that kept the list as it stood at
-- watermark W reads the comments whose mark is past W. It also reads again each block that a kept
-- comment replies to, since a block is read from another item and no mark covers it (api's
-- comment_list_rows.go).
--
-- The mark is written by the same deferred triggers, in the same call of comment_list_mark, by the
-- statement right after the upsert that raises the watermark, so the two are one fact: the
-- watermark row is locked by the upsert until the writing transaction commits, the marks carry the
-- values in the order their transactions commit, and a reader sees a mark and the write it marks
-- together or neither. A mark outlives its comment, so a deleted comment reads as a mark with no
-- row, which tells the reader to drop it; a comment moved between lists marks both, so the list it
-- left drops it too. No foreign key, for the reason comment_watermarks has none: the triggers run
-- at commit, after a delete of the comment or its owner in the same transaction.
--
-- The migration takes SHARE ROW EXCLUSIVE on comments, comment_mentions and comment_deliveries
-- (ENABLE ALWAYS below) and on comment_watermarks (the guard's create trigger), each held to its
-- commit, and a comment write holds ROW EXCLUSIVE on each table it writes. It takes the comment
-- tables first and comment_watermarks after them, the order a write takes them in, since the
-- deferred triggers write the watermark at the write's commit. A write that takes the comment
-- tables in another order, such as a mention written before its comment is edited, can still
-- close a cycle with it. Under the runner's lock bound (pgmigrate.LockTimeout), which is longer
-- than deadlock_timeout's default of 1 s, either side can then lose: Postgres checks a session for
-- a deadlock once, deadlock_timeout after it starts to wait. The file's own lock_timeout below,
-- shorter than that default, makes this migration give up first instead, with 55P03, applying
-- nothing; the write commits, and the runner tries the migration again.
--
-- PostgreSQL does not disable the five marking and guard triggers (ENABLE ALWAYS below) on a
-- logical replication subscriber: its apply worker writes under session_replication_role =
-- replica, so they fire on the rows it applies, beside the watermarks and marks the publisher
-- sends with them. An operator who subscribes a database to this one disables the five triggers
-- on the subscriber before it applies changes.
set local lock_timeout = '500ms';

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
-- and marks the comment with the value it raised it to. A call naming no owner does nothing. The
-- raise also passes every mark of the list: a restore can leave a watermark below marks that stay,
-- and a mark that the guard below refuses to lower would otherwise fail the write it marks. A mark
-- is written only under its list's watermark row, which the upsert locks, so the marks it reads
-- past the row's newest value are a restore's.
--
-- These functions run in the transaction of whatever writes the rows, so each table and function
-- in them is qualified: a data-only restore loads with search_path empty (pg_dump's set_config),
-- and a trigger it fires resolves no unqualified one. greatest and coalesce are SQL forms, not
-- functions, and take no schema.
create function public.comment_list_mark(mark_issue_key text, mark_artifact_id uuid, mark_comment_id uuid) returns void
language plpgsql as $$
declare
  raised bigint;
begin
  if mark_issue_key is not null then
    insert into public.comment_watermarks as w (issue_key, seq)
      values (mark_issue_key, coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.issue_key = mark_issue_key), 0) + 1)
      on conflict (issue_key) where issue_key is not null
      do update set seq = greatest(w.seq,
        coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.issue_key = mark_issue_key), 0)) + 1
      returning w.seq into raised;
    insert into public.comment_list_marks (issue_key, comment_id, seq) values (mark_issue_key, mark_comment_id, raised)
      on conflict (issue_key, comment_id) where issue_key is not null
      do update set seq = excluded.seq;
  elsif mark_artifact_id is not null then
    insert into public.comment_watermarks as w (artifact_id, seq)
      values (mark_artifact_id, coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.artifact_id = mark_artifact_id), 0) + 1)
      on conflict (artifact_id) where artifact_id is not null
      do update set seq = greatest(w.seq,
        coalesce((select pg_catalog.max(m.seq) from public.comment_list_marks m where m.artifact_id = mark_artifact_id), 0)) + 1
      returning w.seq into raised;
    insert into public.comment_list_marks (artifact_id, comment_id, seq) values (mark_artifact_id, mark_comment_id, raised)
      on conflict (artifact_id, comment_id) where artifact_id is not null
      do update set seq = excluded.seq;
  end if;
end $$;

-- The two trigger functions keep their triggers and their shape, and now mark the comment each
-- write is of as they raise its list.
create or replace function public.comments_watermark() returns trigger language plpgsql as $$
begin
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

-- A write the marking triggers miss, or a rewind or delete the guards miss, hides a change from a
-- kept list, so all five fire in every session, session_replication_role = replica included
-- (ENABLE ALWAYS). A data-only restore with --disable-triggers turns them back on with ENABLE
-- TRIGGER ALL, which leaves each of them firing in ordinary sessions only, and a replica-role write
-- after it would pass them again; so the comment lists keep nothing while any of the five is not
-- in this mode (api's commentListStorageSQL), until this migration's five ENABLE ALWAYS statements
-- run again. The three on the comment tables come before the guards, which lock
-- comment_watermarks (the lock order above).
alter table comments enable always trigger comments_watermark;
alter table comment_mentions enable always trigger comment_mentions_watermark;
alter table comment_deliveries enable always trigger comment_deliveries_watermark;

-- A reader that kept a list at watermark W reads only the comments marked past W, so it holds only
-- while a watermark never goes back and a mark never goes away or down: a watermark set back lets
-- later writes land at values the reader already read past, and a mark deleted or lowered hides
-- the write it marked. Every write of the triggers raises a watermark past its value and every
-- mark of its list and moves a mark up to it, for the same owner and the same comment, and no code
-- deletes a row of either table, so these guards refuse every other update and every delete. A
-- restore that loads these tables with the triggers off passes them, and the comment lists' stamp
-- tells the restore by the storage it leaves (api's commentListStamp).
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

-- The two guards take the same mode as the marking triggers, now that they exist.
alter table comment_watermarks enable always trigger comment_watermarks_guard;
alter table comment_list_marks enable always trigger comment_list_marks_guard;
