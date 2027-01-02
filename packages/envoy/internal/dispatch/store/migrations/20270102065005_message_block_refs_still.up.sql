-- 20270102065005_message_block_refs_still.up.sql: nothing follows message_block_refs any more.
--
-- text_links holds the links of the messages too, and no build that can still run writes or reads this table. Its rows
-- stay until the tables of the messages go. Those can go in an earlier release, so each name here may be gone already.
set local lock_timeout = '500ms';

drop trigger if exists backlink_mark_message_block_refs_insert on public.message_block_refs;
drop trigger if exists backlink_mark_message_block_refs_update on public.message_block_refs;
drop trigger if exists backlink_mark_message_block_refs_delete on public.message_block_refs;
drop trigger if exists backlink_mark_message_block_refs_truncate on public.message_block_refs;
drop trigger if exists message_block_refs_decisions_forms_owed_insert on public.message_block_refs;
drop trigger if exists message_block_refs_refs_forms_owed_delete on public.message_block_refs;
drop trigger if exists text_links_follow_insert on public.message_block_refs;
drop trigger if exists text_links_follow_update on public.message_block_refs;
drop trigger if exists text_links_follow_delete on public.message_block_refs;
drop function if exists public.backlink_mark_message_block_refs();
drop function if exists public.refs_decisions_forms_owe_inserted_message_block_refs();
drop function if exists public.refs_forms_owe_deleted_message_block_refs();
