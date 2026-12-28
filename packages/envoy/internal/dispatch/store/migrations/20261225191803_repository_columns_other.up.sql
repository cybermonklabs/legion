-- A row of these tables stores the projects of the pull requests that it is about, whether the source rule of its repository protects it, and whether some of those pull requests have words that are not read. The columns have no default: an earlier build writes without them.
set local lock_timeout = '500ms';
lock table "public"."branch_commits",
  "public"."ci_check_map_heads",
  "public"."ci_check_maps",
  "public"."ci_check_runs",
  "public"."ci_check_suites",
  "public"."ci_commit_statuses",
  "public"."ci_merged_head_runs",
  "public"."ci_workflow_jobs",
  "public"."ci_workflow_runs",
  "public"."commit_holds",
  "public"."commit_pull_reads",
  "public"."delivery_changes",
  "public"."delivery_pull_requests",
  "public"."delivery_run_jobs",
  "public"."delivery_run_warnings",
  "public"."delivery_runs",
  "public"."deploys",
  "public"."pull_request_attribution_moves",
  "public"."pull_request_event_window_checks",
  "public"."pull_request_former_heads",
  "public"."pull_request_link_reads",
  "public"."pull_request_reads_owed",
  "public"."pull_request_reviews"
  in access exclusive mode nowait;
alter table "public"."branch_commits" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."branch_commits" to dispatch_reader;
  end if;
end
$$;
alter table "public"."ci_check_map_heads" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ci_check_map_heads" to dispatch_reader;
  end if;
end
$$;
alter table "public"."ci_check_maps" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ci_check_maps" to dispatch_reader;
  end if;
end
$$;
alter table "public"."ci_check_runs" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ci_check_runs" to dispatch_reader;
  end if;
end
$$;
alter table "public"."ci_check_suites" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ci_check_suites" to dispatch_reader;
  end if;
end
$$;
alter table "public"."ci_commit_statuses" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ci_commit_statuses" to dispatch_reader;
  end if;
end
$$;
alter table "public"."ci_merged_head_runs" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ci_merged_head_runs" to dispatch_reader;
  end if;
end
$$;
alter table "public"."ci_workflow_jobs" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ci_workflow_jobs" to dispatch_reader;
  end if;
end
$$;
alter table "public"."ci_workflow_runs" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."ci_workflow_runs" to dispatch_reader;
  end if;
end
$$;
alter table "public"."commit_holds" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."commit_holds" to dispatch_reader;
  end if;
end
$$;
alter table "public"."commit_pull_reads" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."commit_pull_reads" to dispatch_reader;
  end if;
end
$$;
alter table "public"."delivery_changes" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."delivery_changes" to dispatch_reader;
  end if;
end
$$;
alter table "public"."delivery_pull_requests" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."delivery_pull_requests" to dispatch_reader;
  end if;
end
$$;
alter table "public"."delivery_run_jobs" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."delivery_run_jobs" to dispatch_reader;
  end if;
end
$$;
alter table "public"."delivery_run_warnings" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."delivery_run_warnings" to dispatch_reader;
  end if;
end
$$;
alter table "public"."delivery_runs" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."delivery_runs" to dispatch_reader;
  end if;
end
$$;
alter table "public"."deploys" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."deploys" to dispatch_reader;
  end if;
end
$$;
alter table "public"."pull_request_attribution_moves" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_attribution_moves" to dispatch_reader;
  end if;
end
$$;
alter table "public"."pull_request_event_window_checks" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_event_window_checks" to dispatch_reader;
  end if;
end
$$;
alter table "public"."pull_request_former_heads" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_former_heads" to dispatch_reader;
  end if;
end
$$;
alter table "public"."pull_request_link_reads" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_link_reads" to dispatch_reader;
  end if;
end
$$;
alter table "public"."pull_request_reads_owed" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_reads_owed" to dispatch_reader;
  end if;
end
$$;
alter table "public"."pull_request_reviews" add column "target_project_keys" text[], add column "target_owner_required" boolean, add column "target_parties" text[], add column "source_rule_required" boolean, add column "words_unread" boolean, add column "copied_project_keys" text[], add column "copied_owner_required" boolean, add column "copied_parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("target_project_keys", "target_owner_required", "target_parties", "source_rule_required", "words_unread", "copied_project_keys", "copied_owner_required", "copied_parties") on "public"."pull_request_reviews" to dispatch_reader;
  end if;
end
$$;
