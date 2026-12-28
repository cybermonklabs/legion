set local lock_timeout = '3s';
drop policy dispatch_open_role on "public"."merge_bot_tree_checks";
drop policy dispatch_other_roles on "public"."merge_bot_tree_checks";
drop policy dispatch_row_security on "public"."merge_bot_tree_checks";
alter table only "public"."merge_bot_tree_checks" disable row level security;
