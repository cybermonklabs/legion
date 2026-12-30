set local lock_timeout = '500ms';
create trigger meaning_vectors_ask_changed after update of issue_key, artifact_id, block_artifact_id on public.asks
for each row when ((old.issue_key, old.artifact_id, old.block_artifact_id) is distinct from (new.issue_key, new.artifact_id, new.block_artifact_id))
execute function public.meaning_vectors_owner_changed();
create trigger meaning_vectors_ask_insert after insert on public.asks
for each row execute function public.meaning_vectors_owner_changed();
create trigger meaning_vectors_ask_deleted after delete on public.asks
for each row execute function public.meaning_vectors_owner_changed();
