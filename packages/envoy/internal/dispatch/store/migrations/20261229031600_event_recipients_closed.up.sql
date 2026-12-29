-- No request reads or writes event_recipients by itself any more. The write of an event finds and stores its recipients as
-- the tables' owner, and the answers view finds its events by dispatch_recipient_event_keys. The append of an event still
-- adds its mark, and the answers view still reads the cursor of the catch-up pass, so a request keeps just these two rights.
alter table only "public"."event_recipients" enable row level security;
create policy dispatch_row_security on "public"."event_recipients" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."event_recipients" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."event_recipients" from dispatch_app;
revoke select, update, delete on public.event_recipients_written from dispatch_app;
revoke insert, update, delete on public.event_recipients_catch_up from dispatch_app;
