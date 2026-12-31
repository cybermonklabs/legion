-- Run by hand, after no process of the build that writes the column serves: each read that it records names it.
alter table public.legion_reads drop column projects;
