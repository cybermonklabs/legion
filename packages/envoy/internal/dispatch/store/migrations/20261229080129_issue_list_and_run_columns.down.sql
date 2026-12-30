set local lock_timeout = '500ms';
lock table only "public"."issues_never_appended" in access exclusive mode nowait;
alter table "public"."issues_never_appended" drop column "project_key";
lock table only "public"."workflow_run_launch_seals" in access exclusive mode nowait;
alter table "public"."workflow_run_launch_seals" drop column "project_key";
lock table only "public"."workflow_run_launches" in access exclusive mode nowait;
alter table "public"."workflow_run_launches" drop column "project_key";
lock table only "public"."workflow_run_reports" in access exclusive mode nowait;
alter table "public"."workflow_run_reports" drop column "project_key";
