-- pgmigrate:non-transactional
-- 20270102142302_user_threads_passed_unread_replies_login.up.sql
--
-- A person's conversations with a reply that is unread although it is not later than read_through. Each read that judges a
-- reply asks for them (inboxsql.ReplyPassedUnread), and they are few or none, so it finds them without a read of the person's other
-- rows.
--
-- It is built concurrently, because every mark and every reply writes user_threads: the build takes SHARE UPDATE EXCLUSIVE,
-- for which no ordinary read or write waits. No row has a list yet.
create index concurrently if not exists user_threads_passed_unread_replies
    on public.user_threads (login) where passed_unread_replies is not null;
