drop trigger merge_bot_build_journal_append_only on merge_bot_build_journal;
drop function merge_bot_build_journal_append_only();
drop table merge_bot_build_journal;
alter table merge_bot_stagings drop column tester;
