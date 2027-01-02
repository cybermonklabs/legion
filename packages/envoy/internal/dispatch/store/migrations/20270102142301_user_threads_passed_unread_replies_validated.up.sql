-- 20270102142301_user_threads_passed_unread_replies_validated.up.sql
--
-- Only the row of a conversation with an agent holds passed_unread_replies. No row holds the list yet, so the check finds none to
-- refuse.
--
-- Locks: SHARE UPDATE EXCLUSIVE on user_threads for the scan, for which no ordinary read or write waits.
set local lock_timeout = '3s';

alter table public.user_threads validate constraint user_threads_passed_unread_replies_of_an_agent;
