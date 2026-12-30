-- 20261230200105_search_items_no_message.up.sql
--
-- From here on, no write of either build leaves search_items a row of a message whose comment stands.
-- A message on an issue is a comment too (20261230200104), with a row of search_items of its own, so
-- a row of kind message beside it counts the post's words twice in search_word_counts and in the statistics
-- of the bm25 indexes, which every reader of search_items weighs a word by. The drain of the release
-- before this one writes such rows, and its walk counts them.
--
-- search_items_no_message, a row trigger before each write of an item whose condition is the message
-- kind, finds the comment by one probe of comments' primary key. Where it stands, the trigger drops
-- the write, returning null, and deletes the message's row, which holds the words of before that
-- write: an edited or a deleted message is then found by none of them. A message with no comment is
-- one the copy has not reached (store.CopyMovedPosts), so its row is what finds it, and the write
-- passes. So does the write of an id that is no uuid, which names no comment. The release pass that
-- copies the posts gives every row that is left to its comment (store.FileMovedPosts), before a
-- process of this release serves. So the counts need no recount, and the release before this one,
-- beside this one or after a rollback, finds the post by its comment's row and has no row of a
-- message to take off a count.
--
-- It runs as its owner: a role whose reads of comments row security narrows would find no comment and
-- let the message's row through. PUBLIC may not execute it.
--
-- An update runs it only where it names a column of the item: the row security's propagation and its
-- fill write a row's project keys alone. An upsert is judged by its insert.
--
-- It stands after the bridge, which makes the comment of each message written from then on and refuses
-- a database that holds a message with neither an issue nor a session: that database keeps the
-- release before this one, whose messages have no comment. And it stands before the copy's record
-- (20261230200110), which starts done where there is no message.
--
-- `create trigger` takes SHARE ROW EXCLUSIVE on search_items, which holds every write and no read,
-- so nothing here reads a table. Half a second, shorter than deadlock_timeout, makes this migration
-- give up first with 55P03, having applied nothing, and the runner tries it again within its retry
-- budget (pgmigrate.RetryLockTimeouts). Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

create function search_items_no_message() returns trigger language plpgsql
  security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if new.id !~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
    return new;
  end if;
  if not exists (select from public.comments c where c.id = new.id::uuid) then
    return new;
  end if;
  delete from public.search_items s where s.kind = new.kind and s.id = new.id;
  return null;
end $$;
revoke execute on function public.search_items_no_message() from public;

create trigger search_items_no_message before insert or update of kind, id, project_key, issue_key, author, written_at,
    node_kind, node_id, name, text, search
  on search_items
  for each row when (new.kind = 'message')
  execute function search_items_no_message();
