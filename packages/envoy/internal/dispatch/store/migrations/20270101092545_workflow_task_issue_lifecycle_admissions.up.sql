-- The task launch gate (legionkit.RequireUnstoppedTaskLaunch) and the launch trigger
-- (record_launch_team_lifecycle) read an issue's last row of this view: a stop or a resume of its
-- work. This text adds two writers to whom the status rules already give that right:
-- - status_role 'managing_architect': the managing architect's permitted move of its child to todo,
--   such as its admission of a never-run child that a person or the controller placed in backlog.
--   Before, the placement stayed the child's last row, so Dispatch refused each launch of the
--   admitted child with RUN_REPORT_CONFLICT.
-- - status_role 'person': a person's move through a session with the person's own token, which the
--   status rules record as the person's, as legion.RecordedStopReasonSQL reads it.
-- The managing parent's park (status_role 'managing_parent') stays out of the view, as before.
-- The columns and their order do not change, so the grants on them stay. The change waits for the
-- open reads of the view, and later reads wait behind it, so a try gives up after three seconds and
-- the runner tries again.
set local lock_timeout = '3s';

create or replace view public.workflow_task_issue_lifecycle with (security_invoker = on) as
select issue_key, id, seq, coalesce(payload->>'legion_label_change' = 'removed', false)
    or payload->>'status' is distinct from 'todo' as stops_work
from public.events
where issue_key is not null and type = 'issue.updated'
    and (payload->>'legion_label_change' = 'removed'
        or (payload->'changed' @> '"status"'::jsonb
            and payload->>'status' in ('backlog', 'icebox', 'triage', 'todo')
            and ((actor->>'kind' = 'user' and actor->>'id' <> '')
                or payload->>'status_role' in ('person', 'controller')
                or (payload->>'status_role' = 'managing_architect' and payload->>'status' = 'todo'))));
