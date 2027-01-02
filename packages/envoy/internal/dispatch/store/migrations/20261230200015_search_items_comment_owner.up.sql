-- 20261230200015_search_items_comment_owner.up.sql
--
-- search_items holds no row of a comment with no issue and no document, whichever build writes it.
-- In the release before this one, the drain of the queue (DrainSearchItemsQueue) reads every comment
-- that the queue names through a comment source with no owner filter, and an operator can queue any
-- item by hand. A row of a direct post would reach an open viewer through the keyword arm that reads
-- search_items, and its words would enter the index's statistics.
--
-- search_items_comment_owner, a row trigger before each write of an item in search_items whose
-- condition is the comment kind, drops the write, returning null, of a comment that has neither
-- an issue nor a document, by one probe of comments' primary key. An id that is no uuid names no
-- comment, and a comment that is gone is let through, and the drain deletes its row as before.
-- None stands before it: no build that writes a comment with neither an issue nor a document runs
-- before its migrations are done, and the release before this one writes none.
--
-- An update runs it only where it names a column of the item: the row security's propagation and its
-- fill write a row's project keys alone. An upsert is judged by its insert.
--
-- `create trigger` takes SHARE ROW EXCLUSIVE on search_items, which holds every write and no read,
-- so nothing here reads a table. Half a second, shorter than deadlock_timeout, makes this migration
-- give up first with 55P03, having applied nothing, and the runner tries it again within its retry
-- budget (pgmigrate.RetryLockTimeouts). Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

create function search_items_comment_owner() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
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
revoke execute on function public.search_items_comment_owner() from public;

create trigger search_items_comment_owner before insert or update of kind, id, project_key, issue_key, author, written_at,
    node_kind, node_id, name, text, search
  on search_items
  for each row when (new.kind = 'comment')
  execute function search_items_comment_owner();
