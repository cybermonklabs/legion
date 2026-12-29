set local lock_timeout = '3s';
drop policy dispatch_open_role on "public"."merge_window_merge_groups";
drop policy dispatch_other_roles on "public"."merge_window_merge_groups";
drop policy dispatch_row_security on "public"."merge_window_merge_groups";
alter table only "public"."merge_window_merge_groups" disable row level security;
