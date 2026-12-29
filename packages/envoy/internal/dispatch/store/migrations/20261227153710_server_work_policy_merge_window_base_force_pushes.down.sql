set local lock_timeout = '3s';
drop policy dispatch_other_roles on "public"."merge_window_base_force_pushes";
drop policy dispatch_row_security on "public"."merge_window_base_force_pushes";
alter table only "public"."merge_window_base_force_pushes" disable row level security;
grant select, insert, update, delete on "public"."merge_window_base_force_pushes" to dispatch_app, dispatch_open;
