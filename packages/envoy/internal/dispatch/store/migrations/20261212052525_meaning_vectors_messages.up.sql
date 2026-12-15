set local lock_timeout = '500ms';
create trigger meaning_vectors_message_changed after update of issue_key, deleted_at on public.messages
for each row when ((old.issue_key, old.deleted_at) is distinct from (new.issue_key, new.deleted_at))
execute function public.meaning_vectors_owner_changed();
create trigger meaning_vectors_message_insert after insert on public.messages
for each row execute function public.meaning_vectors_owner_changed();
create trigger meaning_vectors_message_deleted after delete on public.messages
for each row execute function public.meaning_vectors_owner_changed();
