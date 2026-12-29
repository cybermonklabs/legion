set local lock_timeout = '3s';
drop policy dispatch_open_role on "public"."issue_last_event";
drop policy dispatch_other_roles on "public"."issue_last_event";
drop policy dispatch_row_security on "public"."issue_last_event";
alter table only "public"."issue_last_event" disable row level security;
