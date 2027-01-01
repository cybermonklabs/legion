-- pgmigrate:non-transactional
-- Find the acceptance event for a receipt without reading an issue's other events.
create index concurrently if not exists events_workflow_report_receipt
    on public.events (issue_key, (payload->>'receipt'))
    where type = 'workflow.report.accepted';
