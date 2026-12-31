-- Queue the owner of a document or comment window for the repeat pass also when the window becomes
-- current without a change of its text or its vector.
--
-- A window is current once its vector is of its present text: embedded_hash = content_hash. Only a
-- current window can repeat an earlier one or be repeated (meaning_vectors_set_repeats, migration
-- 20261223070001). A change of the text queues the owner (migration 20261223070002), and so does a
-- change of the vector's copy in meaning_vectors. Where the text is written first, the repeat pass
-- can run before the text is embedded, and it then finds the window not current. If the new vector
-- equals the one that stood, its copy does not change, and nothing queued the owner again: a repeat
-- stayed without its mark and took a place in the graph.
--
-- The trigger calls the function of 20261223070002, which runs as its owner. It is not fired by the
-- writes that the other two triggers queue, so no write queues an owner twice. The release before
-- goes on beside it: its writes queue such an owner too, and its repeat pass takes the row.
--
-- The vectors are compared by operator(public.=), because a dump is loaded with an empty search_path,
-- where IS DISTINCT FROM finds no operator for a vector and the trigger could not be restored.
--
-- CREATE TRIGGER holds SHARE ROW EXCLUSIVE on embeddings for the catalog write alone.
set local lock_timeout = '500ms';

create trigger meaning_vectors_repeat_current after update of embedded_hash on public.embeddings
  for each row when (new.kind in ('document_block', 'comment_block')
    and new.embedded_hash = new.content_hash and old.embedded_hash is distinct from old.content_hash
    and old.content_hash is not distinct from new.content_hash
    and old.model is not distinct from new.model and old.embedding operator(public.=) new.embedding)
  execute function public.meaning_vectors_queue_text_change();
