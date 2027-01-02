-- Drops the three views that kept the old names of the task texts and the report answers for earlier releases.
-- Each row stands in workflow_run_launches or workflow_run_report_answers, which this file does not change.
--
-- lock table takes the tables under a view too, so no statement below waits.
set local lock_timeout = '3s';
lock table public.workflow_launch_task_texts, public.workflow_run_report_refusals,
    public.workflow_run_report_acceptances in access exclusive mode nowait;

-- legion-envoy-vX.Y.Z stopped using workflow_launch_task_texts.
drop view public.workflow_launch_task_texts;

-- legion-envoy-vX.Y.Z stopped using workflow_run_report_refusals.
drop view public.workflow_run_report_refusals;

-- legion-envoy-vX.Y.Z stopped using workflow_run_report_acceptances.
drop view public.workflow_run_report_acceptances;

-- Its trigger was the only caller and went with its view.
-- squawk-ignore ban-drop-function
drop function public.save_launch_task_text();

-- Its trigger was the only caller and went with its view.
-- squawk-ignore ban-drop-function
drop function public.clear_launch_task_text();
