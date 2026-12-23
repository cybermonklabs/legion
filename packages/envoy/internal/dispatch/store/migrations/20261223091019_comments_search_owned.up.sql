-- 20261223091019_comments_search_owned.up.sql
--
-- A comment with no issue and no document, a post of a direct conversation or a message to a role
-- carried to the comment side before its owner is set, stores no search vector and queues no
-- search item, so it is in no search source of either build. Every comment the release before this
-- one writes has an issue or a document, and keeps both as before.
--
-- comments_search (0059, its function 0087's) keeps its function and gains a condition on its
-- trigger, `when (new.issue_key is not null or new.artifact_id is not null)`, so the vector of
-- such a comment stays null. The condition sits on the trigger rather than in the function, since
-- a search trigger's function reads no column of the row but through the normalising functions
-- (api's TestEverySearchTriggerHandsTheParserOnlyNormalisedText).
--
-- search_items_queue_by_id (20261201082432) queues nothing for such a comment: its comment arm
-- returns when neither the old row nor the new one has an issue or a document, and queues as
-- before otherwise, so a comment that moved off its owner queues the row the worker deletes. Its
-- asks and artifacts arms are unchanged. search_items_comment_owner (20261223091020) drops such a
-- comment's row whichever writer writes it.
--
-- `create or replace function` takes no lock on any table. `create or replace trigger` takes SHARE
-- ROW EXCLUSIVE on comments, which holds every write of comments and no read for the moment of the
-- catalog write, and reads no row. Half a second, shorter than deadlock_timeout, makes this
-- migration give up first with 55P03, having applied nothing, and the runner tries it again within
-- its retry budget (internal/pgmigrate/doc.go). Rolling back past it is an image rollback while no
-- comment has no issue and no document.
set local lock_timeout = '500ms';

create or replace function search_items_queue_by_id() returns trigger language plpgsql as $$
begin
  if tg_argv[0] = 'comment' then
    if tg_op = 'DELETE' then
      if old.issue_key is null and old.artifact_id is null then
        return null;
      end if;
    elsif tg_op = 'INSERT' then
      if new.issue_key is null and new.artifact_id is null then
        return null;
      end if;
    elsif old.issue_key is null and old.artifact_id is null and new.issue_key is null and new.artifact_id is null then
      return null;
    end if;
  end if;
  if tg_op = 'DELETE' then
    insert into public.search_items_queue (kind, item_id) values (tg_argv[0], old.id::text);
  else
    insert into public.search_items_queue (kind, item_id) values (tg_argv[0], new.id::text);
  end if;
  return null;
end $$;

create or replace trigger comments_search before insert or update of body on comments
  for each row when (new.issue_key is not null or new.artifact_id is not null)
  execute function comments_search();
