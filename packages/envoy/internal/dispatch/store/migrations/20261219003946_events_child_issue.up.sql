-- pgmigrate:non-transactional
-- Find the events of a named child when its project changes, without scanning unrelated events.
create index concurrently if not exists events_child_issue
	on events (public.dispatch_child_issue_of_event(type, payload))
	where public.dispatch_child_issue_of_event(type, payload) is not null;
