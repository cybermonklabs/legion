set local lock_timeout = '3s';
drop policy dispatch_open_role on "public"."merge_window_label_writes";
drop policy dispatch_other_roles on "public"."merge_window_label_writes";
drop policy dispatch_row_security on "public"."merge_window_label_writes";
alter table only "public"."merge_window_label_writes" disable row level security;
