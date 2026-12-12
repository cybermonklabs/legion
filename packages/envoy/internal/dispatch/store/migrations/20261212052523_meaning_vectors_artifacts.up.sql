set local lock_timeout = '500ms';
create trigger meaning_vectors_artifact_changed after insert or update of project_key, issue_key, kind, created_by or delete on public.artifacts
for each row execute function public.meaning_vectors_owner_changed();
