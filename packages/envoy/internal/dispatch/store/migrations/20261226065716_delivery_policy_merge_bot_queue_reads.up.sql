-- The server alone reads and writes merge_bot_queue_reads, as its owner.
set local lock_timeout = '3s';
alter table only "public"."merge_bot_queue_reads" enable row level security;
create policy dispatch_row_security on "public"."merge_bot_queue_reads" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."merge_bot_queue_reads" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."merge_bot_queue_reads" from dispatch_app;
