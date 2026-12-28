set local lock_timeout = '500ms';
lock table "public"."workflow_run_launch_seals",
  "public"."workflow_run_launches",
  "public"."workflow_run_reports"
  in access exclusive mode nowait;
drop policy dispatch_open_role on "public"."workflow_run_launch_seals";
drop policy dispatch_other_roles on "public"."workflow_run_launch_seals";
drop policy dispatch_row_security on "public"."workflow_run_launch_seals";
alter table only "public"."workflow_run_launch_seals" disable row level security;
drop policy dispatch_open_role on "public"."workflow_run_launches";
drop policy dispatch_other_roles on "public"."workflow_run_launches";
drop policy dispatch_row_security on "public"."workflow_run_launches";
alter table only "public"."workflow_run_launches" disable row level security;
drop policy dispatch_open_role on "public"."workflow_run_reports";
drop policy dispatch_other_roles on "public"."workflow_run_reports";
drop policy dispatch_row_security on "public"."workflow_run_reports";
alter table only "public"."workflow_run_reports" disable row level security;
