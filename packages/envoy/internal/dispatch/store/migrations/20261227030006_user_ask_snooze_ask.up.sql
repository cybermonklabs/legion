-- pgmigrate:non-transactional
-- A changed ask must find its snoozes without walking the snoozes of every login.
create index concurrently if not exists user_ask_snooze_ask
    on public.user_ask_snooze (ask_id);
