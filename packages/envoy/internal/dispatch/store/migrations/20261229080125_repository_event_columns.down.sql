set local lock_timeout = '3s';
alter table public.events drop column "source_rule_required", drop column "words_unread";
