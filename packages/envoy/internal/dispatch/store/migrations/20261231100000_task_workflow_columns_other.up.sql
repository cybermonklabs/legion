-- These rows store their parents' protection. Nullable columns let an earlier build write before the fill.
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
alter table "public"."repository_default_branches" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."repository_default_branches" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_launch_task_texts" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_launch_task_texts" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_people_waits" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_people_waits" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_plan_cancellation_answers" add column "project_key" text, add column "owner" text, add column "parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key", "owner", "parties") on "public"."workflow_plan_cancellation_answers" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_run_report_acceptances" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_run_report_acceptances" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_run_report_refusals" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_run_report_refusals" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_task_attempt_inputs" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_task_attempt_inputs" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_task_attempt_keys" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_task_attempt_keys" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_task_attempts" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_task_attempts" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_task_carried_heads" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."workflow_task_carried_heads" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_task_ci_failures" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_task_ci_failures" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_task_defects" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_task_defects" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_task_failure_rounds" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_task_failure_rounds" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_task_import_continuations" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_task_import_continuations" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_task_imports" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_task_imports" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_task_pull_requests" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."workflow_task_pull_requests" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_task_readiness_repositories" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."workflow_task_readiness_repositories" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_task_slots" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_task_slots" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_task_take_requests" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_task_take_requests" to dispatch_reader;
  end if;
end
$$;
alter table "public"."workflow_task_waits" add column "project_key" text;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key") on "public"."workflow_task_waits" to dispatch_reader;
  end if;
end
$$;
