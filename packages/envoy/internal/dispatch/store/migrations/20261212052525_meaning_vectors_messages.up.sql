set local lock_timeout = '500ms';
create trigger meaning_vectors_message_changed after insert or update of issue_key, author, deleted_at or delete on public.messages
for each row execute function public.meaning_vectors_owner_changed();
