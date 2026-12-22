-- 20261221163024_embeddings_moved_copy.up.sql
--
-- The triggers that keep moved_comment_vectors (20261221163023) equal to the comment_block rows of
-- embeddings that embeddings.moved marks and that hold a vector and a project, whichever build
-- writes them, in the writer's own transaction and under the mirroring guard as outside it. Three
-- row triggers, one per event, since PostgreSQL refuses an insert trigger's condition that names
-- `old` and a delete trigger's that names `new`, and one statement trigger, all on one function,
-- embeddings_moved_copy:
--
--   embeddings_moved_copy_insert    a marked window's insert.
--   embeddings_moved_copy_update    an update of a window marked before or after it that changes
--                                   a copied column, the mark or the project. A claim or an
--                                   extension of a claim changes none of them, so it writes
--                                   nothing.
--   embeddings_moved_copy_delete    a marked window's delete.
--   embeddings_moved_copy_truncate  a truncate of embeddings, which empties the table; no
--                                   production path truncates embeddings.
--
-- An insert or an update whose row holds a vector, a model and a project upserts the copy as the
-- row now stands: a pending window's later embed, a text rewrite that keeps the old vector, a
-- re-embed, a model change. An update that clears the vector, as the coverage pass's drop of
-- foreign vectors does, or that leaves the window unmarked, and a delete, remove the copy; an
-- update that changes the project moves it. A row with no project, a direct post's window, has no
-- copy, as meaning_vectors_owner gives such a window none.
--
-- The function plans each statement with its values (plan_cache_mode = force_custom_plan), so
-- PostgreSQL prunes every partition but the row's own at plan time and takes no lock on them,
-- where a generic plan would lock every partition, the default among them, before pruning them.
--
-- `create function` takes no lock on any table, and each `create trigger` takes SHARE ROW
-- EXCLUSIVE on embeddings, which holds every write of embeddings and no read until commit, and
-- reads no row. No stored window is marked before the mirror migrations, which come after this
-- one, so no copy needs a backfill. Half a second, shorter than deadlock_timeout, makes this
-- migration give up first with 55P03, having applied nothing, and the runner tries it again within
-- its retry budget (internal/pgmigrate/doc.go). Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

create function embeddings_moved_copy() returns trigger
language plpgsql set plan_cache_mode = force_custom_plan as $$
declare
  v_holds boolean;
begin
  if tg_op = 'TRUNCATE' then
    truncate public.moved_comment_vectors;
    return null;
  end if;
  if tg_op = 'DELETE' then
    if old.project_key is not null then
      delete from public.moved_comment_vectors where project_key = old.project_key and id = old.id;
    end if;
    return null;
  end if;
  v_holds := new.kind = 'comment_block' and new.moved and new.embedding is not null
    and new.model is not null and new.project_key is not null;
  if tg_op = 'UPDATE' and old.project_key is not null
     and (not v_holds or old.project_key <> new.project_key or old.id <> new.id) then
    delete from public.moved_comment_vectors where project_key = old.project_key and id = old.id;
  end if;
  if v_holds then
    insert into public.moved_comment_vectors (project_key, id, comment_id, covers, model, embedded_at,
                                              embedded_hash, content_hash, embedding)
    values (new.project_key, new.id, pg_catalog.split_part(pg_catalog.split_part(new.id, '#', 1), '/', 2)::uuid, new.covers,
            new.model, new.embedded_at, new.embedded_hash, new.content_hash, new.embedding)
    on conflict (project_key, id) do update
      set comment_id = excluded.comment_id,
          covers = excluded.covers,
          model = excluded.model,
          embedded_at = excluded.embedded_at,
          embedded_hash = excluded.embedded_hash,
          content_hash = excluded.content_hash,
          embedding = excluded.embedding;
  end if;
  return null;
end $$;

create trigger embeddings_moved_copy_insert after insert on embeddings
  for each row when (new.kind = 'comment_block' and new.moved)
  execute function embeddings_moved_copy();

-- The vector is compared by a plain `=`, which pg_dump writes as OPERATOR(public.=): an
-- IS DISTINCT FROM over it is written without its schema, and pg_restore, whose search_path is
-- empty, then finds no vector operator and fails to create the trigger.
create trigger embeddings_moved_copy_update after update on embeddings
  for each row when (
    ((old.kind = 'comment_block' and old.moved) or (new.kind = 'comment_block' and new.moved))
    and ((old.covers, old.model, old.embedded_at, old.embedded_hash, old.content_hash, old.moved,
          old.project_key)
           is distinct from
           (new.covers, new.model, new.embedded_at, new.embedded_hash, new.content_hash, new.moved,
            new.project_key)
         or (old.embedding is null) <> (new.embedding is null)
         or not (old.embedding = new.embedding)))
  execute function embeddings_moved_copy();

create trigger embeddings_moved_copy_delete after delete on embeddings
  for each row when (old.kind = 'comment_block' and old.moved)
  execute function embeddings_moved_copy();

create trigger embeddings_moved_copy_truncate after truncate on embeddings
  for each statement execute function embeddings_moved_copy();
