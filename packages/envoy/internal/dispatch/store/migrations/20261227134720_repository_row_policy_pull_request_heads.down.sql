set local lock_timeout = '3s';
drop policy dispatch_open_role on "public"."pull_request_heads";
drop policy dispatch_other_roles on "public"."pull_request_heads";
drop policy dispatch_row_security on "public"."pull_request_heads";
alter table only "public"."pull_request_heads" disable row level security;
