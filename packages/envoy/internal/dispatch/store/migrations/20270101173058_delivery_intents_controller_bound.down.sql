-- Drops controller_bound. Run it only after no process of the build that writes the column serves: each of its
-- intent writes names it. The drop takes ACCESS EXCLUSIVE on delivery_intents until the transaction ends, and
-- rewrites no row.
set local lock_timeout = '500ms';
alter table public.delivery_intents drop column controller_bound;
