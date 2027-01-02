-- 20270102060003_drop_comments_search.up.sql: comments loses its column of search words, which no request reads.
--
-- Search reads search_items, which its worker fills from the text. In the releases from the rollback floor on, only the refresh
-- of the older word counts reads the column. It asks the catalog first, and where the column is gone it does nothing.
-- So the function comments_search_term_queue() loses its trigger and stays, unused, beside the tables of those counts.
--
-- The first statement takes the strongest lock of the file, so no later one waits while it holds the table. The queue's trigger
-- names the column, so PostgreSQL refuses to drop the column while that trigger stands, and a write between two
-- transactions would leave its comment out of the queue. So one transaction makes the trigger again and drops the column. It
-- rewrites no row.
--
-- No .down.sql: no release at or above the rollback floor needs the column.
set local lock_timeout = '1s';

drop trigger comments_search_term_queue on public.comments;

drop trigger comments_search on public.comments;
-- squawk-ignore ban-drop-function
drop function public.comments_search();

drop trigger comments_search_items_queue on public.comments;
create trigger comments_search_items_queue
  after insert or delete or update of body, edited_at, issue_key, artifact_id, author on public.comments
  for each row execute function public.search_items_queue_by_id('comment');

-- squawk-ignore ban-drop-function
drop function public.dispatch_comment_search_keys(tsquery, text, integer);

alter table public.comments
  -- legion-envoy-v62.3.0 stopped using comments.search in its requests.
  -- squawk-ignore ban-drop-column
  drop column search;
