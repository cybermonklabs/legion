set local lock_timeout = '3s';
drop policy dispatch_open_role on "public"."merge_window_code_owners";
drop policy dispatch_other_roles on "public"."merge_window_code_owners";
drop policy dispatch_row_security on "public"."merge_window_code_owners";
alter table only "public"."merge_window_code_owners" disable row level security;
