set local lock_timeout = '500ms';
lock table only public.events in access exclusive mode nowait;
alter table public.events drop column "source_rule_required", drop column "words_unread";
