-- pgmigrate:non-transactional
-- Serves comment_reached_sessions for one comment: each session that an event about it reached. person_nodes_bring asks
-- it at each write that can change a person's list.
create index concurrently if not exists event_recipients_of_comment
    on public.event_recipients (comment_id, addressee)
    where addressee_kind = 'session' and comment_id is not null;
