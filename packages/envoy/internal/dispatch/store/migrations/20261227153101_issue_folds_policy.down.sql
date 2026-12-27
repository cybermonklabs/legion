set local lock_timeout = '500ms';
lock table only "public"."issue_folds" in access exclusive mode nowait;
drop policy dispatch_other_roles on "public"."issue_folds";
drop policy dispatch_row_security on "public"."issue_folds";
alter table only "public"."issue_folds" disable row level security;
