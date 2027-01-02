-- pgmigrate:non-transactional
-- Serves comment_reached_sessions for one session: each comment that reached it through an event. person_nodes_settle asks
-- it when a session gets a person.
create index concurrently if not exists event_recipients_of_session
    on public.event_recipients (addressee, comment_id)
    where addressee_kind = 'session' and comment_id is not null;
