-- Run by hand, after no process of the build that writes the column serves: each of its tries names it.
alter table public.delivery_intents drop column holder_at_send;
