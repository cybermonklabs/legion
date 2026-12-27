set local lock_timeout = '500ms';
lock table only "public"."issues_never_appended" in access exclusive mode nowait;
drop policy dispatch_other_roles on "public"."issues_never_appended";
drop policy dispatch_row_security on "public"."issues_never_appended";
alter table only "public"."issues_never_appended" disable row level security;
