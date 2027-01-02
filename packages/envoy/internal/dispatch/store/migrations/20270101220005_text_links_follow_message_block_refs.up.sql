-- 20270101220005_text_links_follow_message_block_refs.up.sql — text_links follows each write of message_block_refs.
--
-- At the commit, text_links_follow makes the rows of each text right whose links in message_block_refs changed.
-- The WHEN conditions queue one call for each text, not one for each row. 20270101220000_text_links.up.sql
-- says how. They name OLD or NEW, so each event has a trigger of its own. All three fire in a session with
-- session_replication_role = replica too, such as a restore.
--
-- The trigger of an update names the columns that a row of text_links is made from, so a write of the keys
-- alone fires none.
--
-- The triggers change no answer, and the release before writes message_block_refs under them as before, so a
-- rollback is an image rollback.
set local lock_timeout = '500ms';

create constraint trigger text_links_follow_insert
  after insert on public.message_block_refs deferrable initially deferred for each row
  when (case when strpos(concat(current_setting('dispatch.text_links_queued', true)), ',message ' || new.message_id || ',') = 0
    then set_config('dispatch.text_links_queued',
      concat(right(current_setting('dispatch.text_links_queued', true), 1000), ',message ' || new.message_id || ','), true) <> ''
    else false end)
  execute function public.text_links_follow_row();
create constraint trigger text_links_follow_update
  after update of
    message_id, block_id, kind, to_kind, to_id, created_at, source_seq
  on public.message_block_refs deferrable initially deferred for each row
  when (case when strpos(concat(current_setting('dispatch.text_links_queued', true)), ',message ' || old.message_id || ',') = 0
      or strpos(concat(current_setting('dispatch.text_links_queued', true)), ',message ' || new.message_id || ',') = 0
    then set_config('dispatch.text_links_queued',
      concat(right(current_setting('dispatch.text_links_queued', true), 1000), ',message ' || old.message_id || ',', ',message ' || new.message_id || ','), true) <> ''
    else false end)
  execute function public.text_links_follow_row();
create constraint trigger text_links_follow_delete
  after delete on public.message_block_refs deferrable initially deferred for each row
  when (case when strpos(concat(current_setting('dispatch.text_links_queued', true)), ',message ' || old.message_id || ',') = 0
    then set_config('dispatch.text_links_queued',
      concat(right(current_setting('dispatch.text_links_queued', true), 1000), ',message ' || old.message_id || ','), true) <> ''
    else false end)
  execute function public.text_links_follow_row();
alter table public.message_block_refs
  enable always trigger text_links_follow_insert,
  enable always trigger text_links_follow_update,
  enable always trigger text_links_follow_delete;
