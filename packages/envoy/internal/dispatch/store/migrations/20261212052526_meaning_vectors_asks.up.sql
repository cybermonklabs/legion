set local lock_timeout = '500ms';
create trigger meaning_vectors_ask_changed after insert or update of issue_key, artifact_id, block_artifact_id, author or delete on public.asks
for each row execute function public.meaning_vectors_owner_changed();
