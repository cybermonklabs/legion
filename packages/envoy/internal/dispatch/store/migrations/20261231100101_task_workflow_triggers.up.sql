-- Task workflow rows take their parents' protection, and parent changes pass it on.
set local lock_timeout = '500ms';
lock table "public"."repository_default_branches",
  "public"."workflow_launch_task_texts",
  "public"."workflow_people_waits",
  "public"."workflow_plan_cancellation_answers",
  "public"."workflow_run_report_acceptances",
  "public"."workflow_run_report_refusals",
  "public"."workflow_run_reports",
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
  in share row exclusive mode nowait;
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "source_rule_required", "target_owner_required", "target_parties", "target_project_keys", "words_unread" on public.repository_default_branches for each row execute function public.repository_default_branches_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.repository_default_branches for each row when (((old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null) and ((new.target_project_keys is null) or new.source_rule_required is null or new.words_unread is null)) execute function public.repository_default_branches_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.workflow_launch_task_texts for each row execute function public.workflow_launch_task_texts_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_launch_task_texts for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_launch_task_texts_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.workflow_people_waits for each row execute function public.workflow_people_waits_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_people_waits for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_people_waits_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "owner", "parties", "plan_id", "project_key" on public.workflow_plan_cancellation_answers for each row execute function public.workflow_plan_cancellation_answers_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_plan_cancellation_answers for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.workflow_plan_cancellation_answers_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "project_key", "receipt_id" on public.workflow_run_report_acceptances for each row execute function public.workflow_run_report_acceptances_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_run_report_acceptances for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_run_report_acceptances_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.workflow_run_report_refusals for each row execute function public.workflow_run_report_refusals_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_run_report_refusals for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_run_report_refusals_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.workflow_task_attempt_inputs for each row execute function public.workflow_task_attempt_inputs_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_task_attempt_inputs for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_task_attempt_inputs_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.workflow_task_attempt_keys for each row execute function public.workflow_task_attempt_keys_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_task_attempt_keys for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_task_attempt_keys_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.workflow_task_attempts for each row execute function public.workflow_task_attempts_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_task_attempts for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_task_attempts_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "issue_key", "pull_request", "repository", "source_rule_required", "target_owner_required", "target_parties", "target_project_keys", "words_unread" on public.workflow_task_carried_heads for each row execute function public.workflow_task_carried_heads_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_task_carried_heads for each row when (((old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null) and ((new.target_project_keys is null) or new.source_rule_required is null or new.words_unread is null)) execute function public.workflow_task_carried_heads_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.workflow_task_ci_failures for each row execute function public.workflow_task_ci_failures_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_task_ci_failures for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_task_ci_failures_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.workflow_task_defects for each row execute function public.workflow_task_defects_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_task_defects for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_task_defects_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.workflow_task_failure_rounds for each row execute function public.workflow_task_failure_rounds_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_task_failure_rounds for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_task_failure_rounds_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.workflow_task_import_continuations for each row execute function public.workflow_task_import_continuations_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_task_import_continuations for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_task_import_continuations_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.workflow_task_imports for each row execute function public.workflow_task_imports_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_task_imports for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_task_imports_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "issue_key", "number", "repo", "source_rule_required", "target_owner_required", "target_parties", "target_project_keys", "words_unread" on public.workflow_task_pull_requests for each row execute function public.workflow_task_pull_requests_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_task_pull_requests for each row when (((old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null) and ((new.target_project_keys is null) or new.source_rule_required is null or new.words_unread is null)) execute function public.workflow_task_pull_requests_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "copied_owner_required", "copied_parties", "copied_project_keys", "source_rule_required", "target_owner_required", "target_parties", "target_project_keys", "words_unread" on public.workflow_task_readiness_repositories for each row execute function public.workflow_task_readiness_repositories_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_task_readiness_repositories for each row when (((old.target_project_keys is null) or old.source_rule_required is null or old.words_unread is null) and ((new.target_project_keys is null) or new.source_rule_required is null or new.words_unread is null)) execute function public.workflow_task_readiness_repositories_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.workflow_task_slots for each row execute function public.workflow_task_slots_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_task_slots for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_task_slots_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.workflow_task_take_requests for each row execute function public.workflow_task_take_requests_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_task_take_requests for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_task_take_requests_row_security_stamp();
create or replace trigger zz_row_security_stamp before insert or update of "issue_key", "project_key" on public.workflow_task_waits for each row execute function public.workflow_task_waits_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.workflow_task_waits for each row when ((old.project_key is null) and (new.project_key is null)) execute function public.workflow_task_waits_row_security_stamp();
create or replace trigger zz_row_security_propagate after insert or update on public.workflow_run_reports for each row execute function public.workflow_run_reports_row_security_propagate();
