set local lock_timeout = '3s';
drop policy dispatch_open_role on "public"."merge_bot_staging_cancels";
drop policy dispatch_other_roles on "public"."merge_bot_staging_cancels";
drop policy dispatch_row_security on "public"."merge_bot_staging_cancels";
alter table only "public"."merge_bot_staging_cancels" disable row level security;
