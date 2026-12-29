-- pgmigrate:non-transactional
-- 20261229093001_comment_deliveries_open_receipts.up.sql
-- The settling pass (api.settleCommentReceipts) walks the attempts whose write receipt is still
-- pending, by (session_id, comment_id, target, attempt), a page at a time. Few attempts are pending
-- at once, since a session answers its promise within seconds, so this partial index stays small,
-- and the pass reads it instead of comment_deliveries, which grows with every post.
--
-- It is built concurrently, outside the runner's transaction, as
-- 20261114081435_message_deliveries_session_taken.up.sql is: a plain build would hold SHARE on
-- comment_deliveries, which blocks every write, for a read of the table. A failed build leaves an
-- INVALID index of this name, which the runner drops and builds again on the next boot.
create index concurrently if not exists comment_deliveries_open_receipts
  on comment_deliveries (session_id, comment_id, target, attempt) where write_receipt = 'pending';
