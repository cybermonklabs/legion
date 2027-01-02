-- The event id of the copy that envoy-dispatch carry-side-questions stored with its own send of a side question
-- after a way back to an earlier release: the listener answered that send with duplicate false. The earlier
-- release's API sends the same key definition:<id>, so a later 200 marked duplicate proves the copy is the
-- carrier's own only when it names this event id; a role handover keeps the event id and replaces the key.
-- The column is nullable with no default, so the add rewrites no row and an earlier release reads the table as before.
set local lock_timeout = '500ms';
alter table definitions add column side_question_copy_event_id text;
grant select (side_question_copy_event_id) on definitions to dispatch_reader;
