-- pgmigrate:non-transactional
-- 20270102120005_session_owners_login.up.sql
--
-- The sessions that a person proved, and since when, read from the index alone.
--
-- It is built concurrently, so no ordinary read or write of session_owners waits for the build.
create index concurrently if not exists session_owners_login
    on public.session_owners (login, session_id, first_at);
