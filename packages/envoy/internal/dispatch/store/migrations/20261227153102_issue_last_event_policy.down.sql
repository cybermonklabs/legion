set local lock_timeout = '500ms';
lock table only "public"."issue_last_event" in access exclusive mode nowait;
drop policy dispatch_other_roles on "public"."issue_last_event";
drop policy dispatch_row_security on "public"."issue_last_event";
alter table only "public"."issue_last_event" disable row level security;
