-- pgmigrate:non-transactional
-- 20261219003945_events_references_document.up.sql
--
-- The index of a document's references.published events: such an event has no owner column and
-- names its document in its payload alone, which dispatch_document_reference_of_event
-- (20261219003933) reads, and takes that document's key.
-- dispatch_rekey_document_events (20261219003940) reads a document's from here when the document,
-- or a conversation file's session, takes a new key, as the key census does to compare each with
-- its document's key. Without it each re-key would read every event of no owner. It holds an entry
-- for each references.published event alone, so it stays a small part of events.
--
-- The build reads events once and sorts the entries it keeps, against the 30-minute startup probe
-- (infra/gcp/dispatch_kube.go). Built concurrently outside the runner's transaction: the build takes
-- SHARE UPDATE EXCLUSIVE, which holds off no ordinary read or write of events. A failed build leaves
-- an INVALID index of this name, which the runner drops with DROP INDEX CONCURRENTLY and builds again
-- on the next attempt; its .down.sql drops it by hand.
create index concurrently if not exists events_references_document
	on events (public.dispatch_document_reference_of_event(project_key, issue_key, artifact_id, type, payload))
	where public.dispatch_document_reference_of_event(project_key, issue_key, artifact_id, type, payload) is not null;
