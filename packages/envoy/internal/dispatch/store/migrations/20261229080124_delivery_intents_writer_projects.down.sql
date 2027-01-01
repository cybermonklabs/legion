-- Run by hand, after no process of the build that writes the column serves: each of its sends names it.
alter table public.delivery_intents drop column writer_projects;
