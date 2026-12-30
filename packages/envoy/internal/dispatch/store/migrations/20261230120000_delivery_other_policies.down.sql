-- Run it before a build from before this file serves readers while the row security switch is on, or while a project is
-- private or a person's access is limited: such a build reads these tables with the rights of a request.
lock table "public"."delivery_reconcile_progress",
  "public"."delivery_session_group_members",
  "public"."delivery_session_groups",
  "public"."delivery_settings"
  in access exclusive mode nowait;
drop policy dispatch_row_security on "public"."delivery_reconcile_progress";
drop policy dispatch_other_roles on "public"."delivery_reconcile_progress";
alter table only "public"."delivery_reconcile_progress" disable row level security;
grant select, insert, update, delete on "public"."delivery_reconcile_progress" to dispatch_app, dispatch_open;
drop policy dispatch_row_security on "public"."delivery_session_group_members";
drop policy dispatch_other_roles on "public"."delivery_session_group_members";
alter table only "public"."delivery_session_group_members" disable row level security;
grant select, insert, update, delete on "public"."delivery_session_group_members" to dispatch_app, dispatch_open;
drop policy dispatch_row_security on "public"."delivery_session_groups";
drop policy dispatch_other_roles on "public"."delivery_session_groups";
alter table only "public"."delivery_session_groups" disable row level security;
grant select, insert, update, delete on "public"."delivery_session_groups" to dispatch_app, dispatch_open;
drop policy dispatch_row_security on "public"."delivery_settings";
drop policy dispatch_other_roles on "public"."delivery_settings";
alter table only "public"."delivery_settings" disable row level security;
grant select, insert, update, delete on "public"."delivery_settings" to dispatch_app, dispatch_open;
delete from schema_migrations where version = 20261230120000;
