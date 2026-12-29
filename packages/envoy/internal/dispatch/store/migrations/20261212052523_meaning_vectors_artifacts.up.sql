set local lock_timeout = '500ms';
create trigger meaning_vectors_artifact_changed after update of project_key, kind on public.artifacts
for each row when ((case when old.kind = 'doc' then old.project_key end)
  is distinct from (case when new.kind = 'doc' then new.project_key end)) execute function public.meaning_vectors_owner_changed();
create trigger meaning_vectors_artifact_insert after insert on public.artifacts
for each row execute function public.meaning_vectors_owner_changed();
create trigger meaning_vectors_artifact_deleted after delete on public.artifacts
for each row execute function public.meaning_vectors_owner_changed();
