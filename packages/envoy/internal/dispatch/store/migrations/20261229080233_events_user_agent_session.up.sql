-- pgmigrate:non-transactional
-- A session first use must find the agent-state events that name it without scanning other events.
create index concurrently if not exists events_user_agent_session
    on public.events ((payload ->> 'session_id')) where type = 'user_agent_state.updated';
