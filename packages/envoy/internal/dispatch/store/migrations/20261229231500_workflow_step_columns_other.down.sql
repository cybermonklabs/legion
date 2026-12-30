set local lock_timeout = '3s';
alter table "public"."workflow_step_order" drop column "project_key";
