-- 20261227170015_search_items_comment_owner.up.sql
--
-- search_items holds no row of a comment with no issue and no document, and takes no row of a
-- message, whichever build writes it.
-- In the release before this one, the drain of the queue (DrainSearchItemsQueue) and the fill
-- (FillSearchItems) read every comment through a comment source with no owner filter, and a later
-- reset of search_items_fill runs the fill again. A row of a direct post would reach an
-- open viewer through the keyword arm that reads search_items, and its words would enter the
-- index's statistics.
--
-- search_items_comment_owner, a BEFORE INSERT OR UPDATE row trigger on search_items whose
-- condition is the comment kind, drops the write, returning null, of a comment that has neither
-- an issue nor a document, by one probe of comments' primary key. An id that is no uuid names no
-- comment, and a comment that is gone is let through, and the drain deletes its row as before.
-- None stands before it: no build that writes a comment with neither an issue nor a document runs
-- before its migrations are done, and the release before this one writes none.
--
-- A message on an issue is a comment too (20261227170104), with a row of search_items of its own, so
-- a row of kind message beside it counts the post's words twice in search_word_counts and in the
-- statistics of the bm25 indexes, which every reader of search_items weighs a word by. The drain,
-- the fill and the walk of the release before this one all write or read such rows.
-- search_items_no_message, a BEFORE INSERT OR UPDATE row trigger whose condition is the message
-- kind, drops each such write. A delete passes, and the release pass that copies the moved posts
-- deletes the rows that stand before it in batches (store.DeleteMessageSearchItems), before a
-- process of this release serves. So the counts need no recount, and the release before this one,
-- beside this one or after a rollback, finds the post by its comment's row and has no row of a
-- message to take off a count.
--
-- `create trigger` takes SHARE ROW EXCLUSIVE on search_items, which holds every write and no read,
-- so nothing here reads a table. Half a second, shorter than deadlock_timeout, makes this migration
-- give up first with 55P03, having applied nothing, and the runner tries it again within its retry
-- budget (internal/pgmigrate/doc.go). Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

create function search_items_comment_owner() returns trigger language plpgsql as $$
begin
  if new.id !~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
    return new;
  end if;
  if exists (
    select from public.comments c
     where c.id = new.id::uuid and c.issue_key is null and c.artifact_id is null
  ) then
    return null;
  end if;
  return new;
end $$;

create trigger search_items_comment_owner before insert or update on search_items
  for each row when (new.kind = 'comment')
  execute function search_items_comment_owner();

create function search_items_no_message() returns trigger language plpgsql as $$
begin
  return null;
end $$;

create trigger search_items_no_message before insert or update on search_items
  for each row when (new.kind = 'message')
  execute function search_items_no_message();
