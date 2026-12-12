set local lock_timeout = '500ms';
create trigger meaning_vectors_comment_changed after update of issue_key, artifact_id, deleted_at on public.comments
for each row when ((old.issue_key, old.artifact_id, old.deleted_at) is distinct from (new.issue_key, new.artifact_id, new.deleted_at))
execute function public.meaning_vectors_owner_changed();
create trigger meaning_vectors_comment_insert after insert on public.comments
for each row execute function public.meaning_vectors_owner_changed();
create trigger meaning_vectors_comment_deleted after delete on public.comments
for each row execute function public.meaning_vectors_owner_changed();
