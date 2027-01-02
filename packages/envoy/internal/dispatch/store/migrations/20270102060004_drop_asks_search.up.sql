-- 20270102060004_drop_asks_search.up.sql: asks loses its column of search words, which no request reads.
--
-- Search reads search_items, which its worker fills from the text. In the releases from the rollback floor on, only the refresh
-- of the older word counts reads the column. It asks the catalog first, and where the column is gone it does nothing.
-- So the function asks_search_term_queue() loses its trigger and stays, unused, beside the tables of those counts.
--
-- The first statement takes the strongest lock of the file, so no later one waits while it holds the table. The queue's trigger
-- names the column, so PostgreSQL refuses to drop the column while that trigger stands, and a write between two
-- transactions would leave its ask out of the queue. So one transaction makes the trigger again and drops the column. It
-- rewrites no row.
--
-- No .down.sql: no release at or above the rollback floor needs the column.
set local lock_timeout = '1s';

drop trigger asks_search_term_queue on public.asks;

drop trigger asks_search on public.asks;
-- squawk-ignore ban-drop-function
drop function public.asks_search();

drop trigger asks_search_items_queue on public.asks;
create trigger asks_search_items_queue
  after insert or delete or update of question, options, answer, edited_at, issue_key, artifact_id, block_artifact_id, author on public.asks
  for each row execute function public.search_items_queue_by_id('ask');

-- squawk-ignore ban-drop-function
drop function public.dispatch_ask_search_keys(tsquery, text, integer);

alter table public.asks
  -- legion-envoy-v62.3.0 stopped using asks.search in its requests.
  -- squawk-ignore ban-drop-column
  drop column search;
