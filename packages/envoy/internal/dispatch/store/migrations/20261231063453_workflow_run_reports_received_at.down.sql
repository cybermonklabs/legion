set local lock_timeout = '500ms';
lock table only "public"."workflow_run_reports" in access exclusive mode nowait;
alter table "public"."workflow_run_reports" drop column "received_at";
