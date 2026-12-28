set local lock_timeout = '3s';
drop policy dispatch_open_role on "public"."issue_folds";
drop policy dispatch_other_roles on "public"."issue_folds";
drop policy dispatch_row_security on "public"."issue_folds";
alter table only "public"."issue_folds" disable row level security;
