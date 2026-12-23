-- 0097_user_threads_messages_trigger.up.sql
-- replaces: 0097_user_threads_messages_trigger.up.sql sha256:66ea0f16a81bbeb626f418b31c7a63a50ed4d78e12a96c58d4b42af77e5a1ee6
-- LEGION-687: an issue message thread a person wrote in reaches the Replies page like a comment
-- thread. Attaches user_threads_message (0095) in a migration of its own, so the transaction holds
-- messages' lock alone (0075's precedent).
--
-- Migrations `0095_user_threads` through `0099_user_threads_catch_up` build `user_threads`, the
-- table behind the Inbox's Reply rows. Migrations `20261105093500` through `20261105093503` add
-- its dismissal mark and two indexes: `user_threads_inbox`, which the Inbox list reads, and
-- `user_threads_dismissed`. The Dismissed view reads `user_threads_dismissed_covering`
-- (`20261221120305`), which has the key and predicate of `user_threads_dismissed`. Each trigger
-- has its own migration. The trigger's `SHARE ROW EXCLUSIVE` lock makes writes to its table wait;
-- reads do not.
--
-- replaces: 0097_user_threads_messages_trigger.up.sql sha256:5b313cea5a05ab0f0ff39254ffaa40d9c3c2a952f95e7fc59352e6dc299165f9
-- replaces: 0097_user_threads_messages_trigger.up.sql sha256:bda4b9d58a9466584431f5249f44b05a294b120f50b71ebd4133b118423310ef
-- `0095`–`0097` create functions and triggers and refuse or rewrite
-- no row, and `0098` and `0099` write only the table `0095` creates.
create trigger user_threads_message after insert on messages
  for each row execute function user_threads_message();
