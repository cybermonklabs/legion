-- Run by hand, after no process of a build that writes the columns serves: each of its writes names them.
alter table public.messages drop column undelivered_role, drop column undelivered_event_ids;
