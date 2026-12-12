set local lock_timeout = '500ms';
create trigger meaning_vectors_comment_changed after insert or update of issue_key, artifact_id, author, deleted_at or delete on public.comments
for each row execute function public.meaning_vectors_owner_changed();
