-- Run by hand, after no process of the build that reads the columns serves: each of its intent passes names them.
alter table public.delivery_intents drop column unanswered_since, drop column retry_from, drop column undecided;
