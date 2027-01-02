-- 20270102075002_pull_request_heads_claims_gone.up.sql: pull_request_heads loses the claims, which stand in pull_request_items.
--
-- Only the two functions of 20270102075001 named these columns. A call that still runs an older text of them reads
-- pull_request_heads within the second below, and then the drop waits for it. The index pull_request_heads_search_keys goes too.
-- A server whose clock stands still, such as the one that builds the snapshot of the tests, skips that second, which would never end.
--
-- No .down.sql: the two functions write each value into the item, and nothing reads the columns.
select pg_sleep(1) where clock_timestamp() > transaction_timestamp();
set local lock_timeout = '1s';
alter table public.pull_request_heads
  -- No release names pull_request_heads.item_claim_issue_keys in a statement of its own.
  -- squawk-ignore ban-drop-column
  drop column item_claim_issue_keys,
  -- No release names pull_request_heads.item_claims_unread in a statement of its own.
  -- squawk-ignore ban-drop-column
  drop column item_claims_unread,
  -- No release names pull_request_heads.item_own_claimed in a statement of its own.
  -- squawk-ignore ban-drop-column
  drop column item_own_claimed,
  -- No release names pull_request_heads.item_words_unread in a statement of its own.
  -- squawk-ignore ban-drop-column
  drop column item_words_unread;
