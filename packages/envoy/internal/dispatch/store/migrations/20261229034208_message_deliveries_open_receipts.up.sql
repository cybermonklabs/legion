-- pgmigrate:non-transactional
-- 20261229034208_message_deliveries_open_receipts.up.sql
-- The settling pass (api.settleUnconfirmedReceipts) walks the attempts whose write receipt is still
-- pending, by (session_id, message_id, attempt), a page at a time. Few attempts are pending at
-- once, since a session answers its promise within seconds, so this partial index stays small,
-- and the pass reads it instead of message_deliveries, which grows with every message.
--
-- It is built concurrently, outside the runner's transaction, as
-- 20261114081435_message_deliveries_session_taken.up.sql is: a plain build would hold SHARE on
-- message_deliveries, which blocks every write, for a read of the table. A failed build leaves an
-- INVALID index of this name, which the runner drops and builds again on the next boot.
create index concurrently if not exists message_deliveries_open_receipts
  on message_deliveries (session_id, message_id, attempt) where write_receipt = 'pending';
