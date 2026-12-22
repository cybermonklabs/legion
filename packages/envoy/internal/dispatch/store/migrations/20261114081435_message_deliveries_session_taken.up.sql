-- pgmigrate:non-transactional
-- replaces: 20261114081435_message_deliveries_session_taken.up.sql sha256:cc8a21c632342840987138b67ef49d99f82bf63cfa27518bd6fc4769619d10ca
-- 20261114081435_message_deliveries_session_taken.up.sql
-- GET /api/v1/agents/{session_id}/answers (sessionanswers.List) reads one session's message
-- deliveries the listener took, created since an hour before its window: `sent`, handed to the
-- running session, and since 20261114081434 `queued`, stored for a session that is not running
-- and handed over when it runs again. Both are words a person wrote that reach the session, so the
-- read's predicate is `state in ('sent', 'queued')`. message_deliveries_session_created (0147),
-- which backed that read, holds `state = 'sent'` rows alone, so it cannot answer the wider read;
-- this index is that one widened, under a new name, and 20261114081436 drops the old one after it.
--
-- The key and the window are 0147's, (session_id, created_at desc), so the read takes only its
-- window's range of one session, and message_id, the one column the read returns, is carried.
-- The read's own `state in ('sent', 'queued')` (model.DeliveryTakenStatesSQL) is the index's
-- predicate itself, so the read can use this index, and with message_id and `state` carried it is
-- an index-only scan (measured on a scratch database while this change was written: cost 5.26). That
-- is also what makes a cached generic plan, knowing neither the session nor the window's start,
-- choose it over message_deliveries_session (0051, session_id alone). The release before this one
-- reads `state = 'sent'`, which implies this predicate, so it reads through this index as it read
-- through 0147's while the two releases serve together. `state` is carried for that read: the
-- predicate does not imply `state = 'sent'`, so Postgres keeps it as a filter, and a column the
-- index did not carry would turn its index-only scan into a heap read of every row it found.
--
-- It is built `concurrently`, outside the runner's transaction: message_deliveries grows with
-- every message and broadcast copy Dispatch sends, and a plain build would hold SHARE on it, which
-- blocks every write, for the length of a read of the table. A concurrent build takes SHARE UPDATE
-- EXCLUSIVE, which no ordinary read or write waits on, at the cost of two passes over the table
-- and a wait for transactions already open. A failed build leaves an INVALID index of this name
-- on message_deliveries, which the runner drops with DROP INDEX CONCURRENTLY and builds again on
-- the next boot, recording the version only after a build that finished.
--
-- `20261114081436_drop_message_deliveries_session_created` drops the old index after this build.
-- This build uses the `-- pgmigrate:non-transactional` marker in `internal/pgmigrate`.
-- An index build and drop each refuse and rewrite no row.
-- replaces: 20261114081435_message_deliveries_session_taken.up.sql sha256:3e518de5e89f076e6d5a554314f959f227c735118f283cc825c05d125efb24d4
-- replaces: 20261114081435_message_deliveries_session_taken.up.sql sha256:0c18f625f1af3893068ee29102a503ba8027bce8e251fe5e24de221203fdda45
create index concurrently if not exists message_deliveries_session_taken
  on message_deliveries (session_id, created_at desc)
  include (message_id, state)
  where state in ('sent', 'queued');
