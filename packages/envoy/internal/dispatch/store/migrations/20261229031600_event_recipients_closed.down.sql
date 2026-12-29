drop policy dispatch_other_roles on "public"."event_recipients";
drop policy dispatch_row_security on "public"."event_recipients";
alter table only "public"."event_recipients" disable row level security;
revoke all on "public"."event_recipients", public.event_recipients_written, public.event_recipients_catch_up from dispatch_app, dispatch_open;
grant select, insert, update, delete on "public"."event_recipients", public.event_recipients_written, public.event_recipients_catch_up to dispatch_app, dispatch_open;
