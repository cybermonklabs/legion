-- 20261231063453 gave each report stored before it the time it ran as received_at. A report whose
-- decision still waits takes back the time Dispatch received it, so the tester wait notices
-- (api.RunTesterWaitNotices) owe a report that already waited ten minutes its notice on their
-- first pass, and not ten minutes after the release. That time is the earliest acceptance event
-- that names the receipt, or, for a report an import converted from a handoff and accepted with no
-- such event, the time of that handoff. A report with neither keeps the migration's time. A
-- decided report is owed no notice, so it keeps the migration's time too.
update public.workflow_run_reports r
set received_at = least(r.received_at, coalesce(
	(select min(e.created_at) from public.events e
	 where e.issue_key = r.issue_key and e.type = 'workflow.report.accepted' and e.payload->>'receipt' = r.id::text),
	(select h.created_at from public.handoffs h where h.id = r.handoff_id and h.issue_key = r.issue_key),
	r.received_at))
where r.task_decision = 'waiting' and r.state in ('accepted', 'applied');
