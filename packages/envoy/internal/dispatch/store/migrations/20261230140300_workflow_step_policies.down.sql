set local lock_timeout = '500ms';
lock table "public"."workflow_step_fill",
  "public"."workflow_step_order"
  in access exclusive mode nowait;
drop policy dispatch_other_roles on "public"."workflow_step_fill";
drop policy dispatch_row_security on "public"."workflow_step_fill";
alter table "public"."workflow_step_fill" disable row level security;
grant select, insert, update, delete on "public"."workflow_step_fill" to dispatch_app, dispatch_open;
drop policy dispatch_open_role on "public"."workflow_step_order";
drop policy dispatch_other_roles on "public"."workflow_step_order";
drop policy dispatch_row_security on "public"."workflow_step_order";
alter table "public"."workflow_step_order" disable row level security;
