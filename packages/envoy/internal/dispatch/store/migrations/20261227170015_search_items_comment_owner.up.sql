-- 20261227170015_search_items_comment_owner.up.sql
--
-- search_items holds no row of a comment with no issue and no document, whichever build writes it.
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
-- The statement after it deletes each such row that stands.
--
-- The delete writes search_items, and the word counts of its rows (20261219040000) are exact only
-- while every writer takes the search items lock (store.lockSearchItemsQuery) before it writes. So
-- the migration takes that lock first, which waits for the batch of the drain, of the fill or of
-- the counts' walk that holds it. No batch then runs until commit.
--
-- `create trigger` takes SHARE ROW EXCLUSIVE on search_items, which holds no read but every write.
-- So the delete finds its comments by their index on direct_session_id (20261227170001), and reads
-- no other comment under that lock: a comment with neither an issue nor a document has a session
-- (20261227170000). It probes search_items' primary key for each. The release before this one writes
-- no such comment, so it finds no row to delete on a database that no later build wrote. Half a
-- second, shorter than
-- deadlock_timeout, makes this migration give up first with 55P03, having applied nothing, and the
-- runner tries it again within its retry budget (internal/pgmigrate/doc.go). Rolling back past it is
-- an image rollback alone.
set local lock_timeout = '500ms';

select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0);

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

delete from search_items s
 using comments c
 where c.direct_session_id is not null and s.kind = 'comment' and s.id = c.id::text;
