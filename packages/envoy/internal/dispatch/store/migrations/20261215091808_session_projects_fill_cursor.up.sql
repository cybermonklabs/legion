-- 20261215091808_session_projects_fill_cursor.up.sql — how far the fill of session_projects has
-- read the event log.
--
-- The append of each event a proven session writes records its pair in session_projects (events'
-- queueSessionProject), and the start fill records the pairs of the events stored before
-- (access.FillSessionProjects). A build that predates the append's write - the release before,
-- while a release rolls out or after a rollback to it - stores proven acts with no pair. So each
-- boot's fill places the sessions of the events above through_event_id, the newest event id the
-- fill had read when every event at or below it was final (the event log's safe horizon), and
-- moves through_event_id to the horizon it read this time. One row, written by the fill alone.
--
-- This creates a new table and its key's index, and touches no existing table. The release before
-- this one neither reads nor writes it, so rollback is an image rollback alone; the next boot of
-- this release catches up what the release before wrote meanwhile.
create table session_projects_fill_cursor (
    id boolean primary key default true check (id),
    through_event_id bigint not null
);
