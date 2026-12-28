-- Run by hand, after no process of the build that reads the column serves.
alter table public.live_undelivered_marks_owed drop column created_at;
