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
drop policy dispatch_open_role on "public"."branch_commits";
drop policy dispatch_other_roles on "public"."branch_commits";
drop policy dispatch_row_security on "public"."branch_commits";
alter table only "public"."branch_commits" disable row level security;
drop policy dispatch_open_role on "public"."ci_check_map_heads";
drop policy dispatch_other_roles on "public"."ci_check_map_heads";
drop policy dispatch_row_security on "public"."ci_check_map_heads";
alter table only "public"."ci_check_map_heads" disable row level security;
drop policy dispatch_open_role on "public"."ci_check_maps";
drop policy dispatch_other_roles on "public"."ci_check_maps";
drop policy dispatch_row_security on "public"."ci_check_maps";
alter table only "public"."ci_check_maps" disable row level security;
drop policy dispatch_open_role on "public"."ci_check_runs";
drop policy dispatch_other_roles on "public"."ci_check_runs";
drop policy dispatch_row_security on "public"."ci_check_runs";
alter table only "public"."ci_check_runs" disable row level security;
drop policy dispatch_open_role on "public"."ci_check_suites";
drop policy dispatch_other_roles on "public"."ci_check_suites";
drop policy dispatch_row_security on "public"."ci_check_suites";
alter table only "public"."ci_check_suites" disable row level security;
drop policy dispatch_open_role on "public"."ci_commit_statuses";
drop policy dispatch_other_roles on "public"."ci_commit_statuses";
drop policy dispatch_row_security on "public"."ci_commit_statuses";
alter table only "public"."ci_commit_statuses" disable row level security;
drop policy dispatch_open_role on "public"."ci_merged_head_runs";
drop policy dispatch_other_roles on "public"."ci_merged_head_runs";
drop policy dispatch_row_security on "public"."ci_merged_head_runs";
alter table only "public"."ci_merged_head_runs" disable row level security;
drop policy dispatch_open_role on "public"."ci_workflow_jobs";
drop policy dispatch_other_roles on "public"."ci_workflow_jobs";
drop policy dispatch_row_security on "public"."ci_workflow_jobs";
alter table only "public"."ci_workflow_jobs" disable row level security;
drop policy dispatch_open_role on "public"."ci_workflow_runs";
drop policy dispatch_other_roles on "public"."ci_workflow_runs";
drop policy dispatch_row_security on "public"."ci_workflow_runs";
alter table only "public"."ci_workflow_runs" disable row level security;
drop policy dispatch_open_role on "public"."commit_holds";
drop policy dispatch_other_roles on "public"."commit_holds";
drop policy dispatch_row_security on "public"."commit_holds";
alter table only "public"."commit_holds" disable row level security;
drop policy dispatch_open_role on "public"."commit_pull_reads";
drop policy dispatch_other_roles on "public"."commit_pull_reads";
drop policy dispatch_row_security on "public"."commit_pull_reads";
alter table only "public"."commit_pull_reads" disable row level security;
drop policy dispatch_open_role on "public"."delivery_changes";
drop policy dispatch_other_roles on "public"."delivery_changes";
drop policy dispatch_row_security on "public"."delivery_changes";
alter table only "public"."delivery_changes" disable row level security;
drop policy dispatch_open_role on "public"."delivery_pull_requests";
drop policy dispatch_other_roles on "public"."delivery_pull_requests";
drop policy dispatch_row_security on "public"."delivery_pull_requests";
alter table only "public"."delivery_pull_requests" disable row level security;
drop policy dispatch_open_role on "public"."delivery_run_jobs";
drop policy dispatch_other_roles on "public"."delivery_run_jobs";
drop policy dispatch_row_security on "public"."delivery_run_jobs";
alter table only "public"."delivery_run_jobs" disable row level security;
drop policy dispatch_open_role on "public"."delivery_run_warnings";
drop policy dispatch_other_roles on "public"."delivery_run_warnings";
drop policy dispatch_row_security on "public"."delivery_run_warnings";
alter table only "public"."delivery_run_warnings" disable row level security;
drop policy dispatch_open_role on "public"."delivery_runs";
drop policy dispatch_other_roles on "public"."delivery_runs";
drop policy dispatch_row_security on "public"."delivery_runs";
alter table only "public"."delivery_runs" disable row level security;
drop policy dispatch_open_role on "public"."deploys";
drop policy dispatch_other_roles on "public"."deploys";
drop policy dispatch_row_security on "public"."deploys";
alter table only "public"."deploys" disable row level security;
drop policy dispatch_open_role on "public"."pull_request_attribution_moves";
drop policy dispatch_other_roles on "public"."pull_request_attribution_moves";
drop policy dispatch_row_security on "public"."pull_request_attribution_moves";
alter table only "public"."pull_request_attribution_moves" disable row level security;
drop policy dispatch_open_role on "public"."pull_request_event_window_checks";
drop policy dispatch_other_roles on "public"."pull_request_event_window_checks";
drop policy dispatch_row_security on "public"."pull_request_event_window_checks";
alter table only "public"."pull_request_event_window_checks" disable row level security;
drop policy dispatch_open_role on "public"."pull_request_former_heads";
drop policy dispatch_other_roles on "public"."pull_request_former_heads";
drop policy dispatch_row_security on "public"."pull_request_former_heads";
alter table only "public"."pull_request_former_heads" disable row level security;
drop policy dispatch_open_role on "public"."pull_request_link_reads";
drop policy dispatch_other_roles on "public"."pull_request_link_reads";
drop policy dispatch_row_security on "public"."pull_request_link_reads";
alter table only "public"."pull_request_link_reads" disable row level security;
drop policy dispatch_open_role on "public"."pull_request_reads_owed";
drop policy dispatch_other_roles on "public"."pull_request_reads_owed";
drop policy dispatch_row_security on "public"."pull_request_reads_owed";
alter table only "public"."pull_request_reads_owed" disable row level security;
drop policy dispatch_open_role on "public"."pull_request_reviews";
drop policy dispatch_other_roles on "public"."pull_request_reviews";
drop policy dispatch_row_security on "public"."pull_request_reviews";
alter table only "public"."pull_request_reviews" disable row level security;
