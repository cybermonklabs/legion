-- pgmigrate:non-transactional
-- 20270102120005_session_owners_login.down.sql
drop index concurrently if exists public.session_owners_login;
