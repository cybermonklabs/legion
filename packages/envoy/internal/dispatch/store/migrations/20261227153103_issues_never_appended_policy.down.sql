set local lock_timeout = '3s';
drop policy dispatch_open_role on "public"."issues_never_appended";
drop policy dispatch_other_roles on "public"."issues_never_appended";
drop policy dispatch_row_security on "public"."issues_never_appended";
alter table only "public"."issues_never_appended" disable row level security;
