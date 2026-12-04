-- pgmigrate:non-transactional
-- 20261203134319_user_agent_thread_dismissed_login_message.up.sql
--
-- The index of one person's dismissed direct conversations ordered by message id
-- (dispatch://INFRA-7293): user_agent_thread_dismissed's primary key is (message_id, login) so
-- 20261105093507's trigger deletes by root id without scanning a person's dismissals, and its
-- secondary index leads with (login, dismissed_at desc, message_id desc) for the Inbox's
-- Dismissed view. GET /api/v2/me/marks pages the message kind ordered by message_id and counts
-- one person's marks through an index-only scan, which needs (login, message_id).
--
-- Built concurrently in its own non-transactional migration so ordinary reads and writes of
-- user_agent_thread_dismissed do not wait on the build and the pre-deploy census exempts it from
-- its table-size limit (store/README.md).
create index concurrently if not exists user_agent_thread_dismissed_login_message
  on user_agent_thread_dismissed (login, message_id);
