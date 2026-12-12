set local lock_timeout = '500ms';
create trigger meaning_vectors_issue_changed after insert or update of project_key, created_by or delete on public.issues
for each row execute function public.meaning_vectors_owner_changed();
