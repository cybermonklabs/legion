-- pgmigrate:non-transactional
-- 20261219003944_events_session_subject.up.sql
--
-- The index of a session's own events: dispatch_rekey_session_subject_events (20261219003942) reads
-- the events of no owner whose subject is the session a placement or a tie changes, and the key
-- census compares each with the session's key. Without it each placement would read every event of
-- no owner. It holds an entry only for an event of no owner whose kind is a session's
-- (dispatch_session_subject_of_event, 20261219003933), user_agent_state.updated today, so it stays
-- a small part of events.
--
-- The build reads events once and sorts the entries it keeps, against the 30-minute startup probe
-- (infra/gcp/dispatch_kube.go). Built concurrently outside the runner's transaction: the build takes
-- SHARE UPDATE EXCLUSIVE, which holds off no ordinary read or write of events. A failed build leaves
-- an INVALID index of this name, which the runner drops with DROP INDEX CONCURRENTLY and builds again
-- on the next attempt; its .down.sql drops it by hand.
create index concurrently if not exists events_session_subject
	on events (public.dispatch_session_subject_of_event(project_key, issue_key, artifact_id, type, payload))
	where public.dispatch_session_subject_of_event(project_key, issue_key, artifact_id, type, payload) is not null;
