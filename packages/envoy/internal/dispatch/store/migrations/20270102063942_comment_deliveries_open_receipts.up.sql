-- pgmigrate:non-transactional
-- 20270102063942_comment_deliveries_open_receipts.up.sql
-- The settling pass (conversations.settleCommentReceipts) walks the attempts whose write receipt is
-- still pending, by (session_id, comment_id, target, attempt), a page at a time. Few attempts are
-- pending at once, since a session answers its promise within seconds, so this partial index stays
-- small, and the pass reads it instead of comment_deliveries, which grows with every post.
--
-- The build reads the whole table and holds back no read or write. On a table over 64 MiB the
-- background job runs it while the release serves (store/background-index-builds.md); until then the
-- pass reads comment_deliveries itself. A failed build leaves an INVALID index of this name, which is
-- dropped and built again.
create index concurrently if not exists comment_deliveries_open_receipts
  on comment_deliveries (session_id, comment_id, target, attempt) where write_receipt = 'pending';
