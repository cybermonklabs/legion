drop trigger owe_workflow_task_readiness_trunk on merge_window_repositories;
drop function owe_workflow_task_readiness_trunk();
drop trigger owe_workflow_task_readiness_write on pull_request_window_facts;
drop function owe_workflow_task_readiness_write();
drop function owe_workflow_task_readiness(text, integer, text);
drop function workflow_task_readiness_policy_ref(text, text, text, text, text);
drop function workflow_task_readiness_base_tip(text, text, timestamptz, text, text, timestamptz);
drop table workflow_task_readiness_repositories;
