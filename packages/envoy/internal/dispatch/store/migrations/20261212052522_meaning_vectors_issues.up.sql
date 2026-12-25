set local lock_timeout = '500ms';
create trigger meaning_vectors_issue_changed after update of project_key on public.issues
for each row when (old.project_key is distinct from new.project_key) execute function public.meaning_vectors_owner_changed();
create trigger meaning_vectors_issue_insert after insert on public.issues
for each row execute function public.meaning_vectors_owner_changed();
create trigger meaning_vectors_issue_deleted after delete on public.issues
for each row execute function public.meaning_vectors_owner_changed();
