-- 20261224203453_artifact_versions_search_items_queue.up.sql — queues an issue for each new
-- version of its primary document.
--
-- The worker (store.DrainSearchItemsQueue) makes an issue's row of search_items from the issue's
-- key and title and the newest version of its primary document (issue_embedding_spec), so a new
-- version of that document changes the issue's row. 20261201082432's issues trigger queues the
-- issue on an update of issues.search, which artifact_versions_issues_search writes for such a
-- version; this trigger queues the issue from the version itself, so the issue's row follows its
-- document whether or not anything keeps issues.search. It fires on every version, whatever its
-- markdown, since issue_embedding_spec reads the newest version whatever its markdown. Each version
-- costs one read of its artifact by the primary key, and a version of a primary document one queue
-- row more; while artifact_versions_issues_search stays, such a version queues its issue twice in
-- its transaction, and a worker batch reads an item once however many of its rows name it.
--
-- Locks. create trigger takes SHARE ROW EXCLUSIVE on artifact_versions, which waits for the version
-- writes in flight and holds every later one until this transaction commits, so lock_timeout is
-- half a second, below deadlock_timeout: this migration gives up first, with 55P03 and having
-- applied nothing, and the runner applies it again (20261201082432_search_items_queue's header).
--
-- The way back is an image rollback alone: the release before reads issues.search, which
-- artifact_versions_issues_search still keeps, and the rows this trigger queues only make its
-- worker read the issue again. To drop it by hand:
--   drop trigger artifact_versions_search_items_queue on artifact_versions;
--   drop function artifact_versions_search_items_queue();
--   delete from schema_migrations where version = 20261224203453;
set local lock_timeout = '500ms';

create function artifact_versions_search_items_queue() returns trigger language plpgsql as $$
declare
  v_key text;
begin
  select a.issue_key into v_key from artifacts a where a.id = new.artifact_id and a.is_primary;
  if v_key is not null then
    insert into search_items_queue (kind, item_id) values ('issue', v_key);
  end if;
  return null;
end $$;

create trigger artifact_versions_search_items_queue after insert on artifact_versions
  for each row execute function artifact_versions_search_items_queue();
