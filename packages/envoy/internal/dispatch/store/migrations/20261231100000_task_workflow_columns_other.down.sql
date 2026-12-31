set local lock_timeout = '500ms';
lock table "public"."repository_default_branches",
  "public"."workflow_launch_task_texts",
  "public"."workflow_people_waits",
  "public"."workflow_plan_cancellation_answers",
  "public"."workflow_run_report_acceptances",
  "public"."workflow_run_report_refusals",
  "public"."workflow_task_attempt_inputs",
  "public"."workflow_task_attempt_keys",
  "public"."workflow_task_attempts",
  "public"."workflow_task_carried_heads",
  "public"."workflow_task_ci_failures",
  "public"."workflow_task_defects",
  "public"."workflow_task_failure_rounds",
  "public"."workflow_task_import_continuations",
  "public"."workflow_task_imports",
  "public"."workflow_task_pull_requests",
  "public"."workflow_task_readiness_repositories",
  "public"."workflow_task_slots",
  "public"."workflow_task_take_requests",
  "public"."workflow_task_waits"
  in access exclusive mode nowait;
alter table "public"."repository_default_branches" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "source_rule_required", drop column "words_unread", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."workflow_launch_task_texts" drop column "project_key";
alter table "public"."workflow_people_waits" drop column "project_key";
alter table "public"."workflow_plan_cancellation_answers" drop column "project_key", drop column "owner", drop column "parties";
alter table "public"."workflow_run_report_acceptances" drop column "project_key";
alter table "public"."workflow_run_report_refusals" drop column "project_key";
alter table "public"."workflow_task_attempt_inputs" drop column "project_key";
alter table "public"."workflow_task_attempt_keys" drop column "project_key";
alter table "public"."workflow_task_attempts" drop column "project_key";
alter table "public"."workflow_task_carried_heads" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "source_rule_required", drop column "words_unread", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."workflow_task_ci_failures" drop column "project_key";
alter table "public"."workflow_task_defects" drop column "project_key";
alter table "public"."workflow_task_failure_rounds" drop column "project_key";
alter table "public"."workflow_task_import_continuations" drop column "project_key";
alter table "public"."workflow_task_imports" drop column "project_key";
alter table "public"."workflow_task_pull_requests" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "source_rule_required", drop column "words_unread", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."workflow_task_readiness_repositories" drop column "target_project_keys", drop column "target_owner_required", drop column "target_parties", drop column "source_rule_required", drop column "words_unread", drop column "copied_project_keys", drop column "copied_owner_required", drop column "copied_parties";
alter table "public"."workflow_task_slots" drop column "project_key";
alter table "public"."workflow_task_take_requests" drop column "project_key";
alter table "public"."workflow_task_waits" drop column "project_key";
