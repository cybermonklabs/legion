-- 20261221193000_document_storage_guard.up.sql
-- owner: dispatch documents
--
-- The storage guard: the database refuses a write to a document's stored rows from a connection
-- whose declared schema version is below the document's read floor (document_read_floors,
-- 20261221190100). A connection declares its version in the startup settings it sends,
-- dispatch.schema_version (store.WithSchemaVersion); every connection of a process of this release
-- declares it, its separate pools and its migration runner included. A connection that declares
-- none, as every connection of the release before this one, reads as 0, and a value that is not an
-- integer fails the write too. So a build that cannot read a document's content cannot store a
-- change to it: not a page's deletion, not the repair upload it offers, not its compaction or its
-- block index. A document with no read floor takes every write, from any connection.
--
-- dispatch_storage_guard_refuses reads the document's floor by its key and raises SQLSTATE DSG01,
-- naming the guarded table as the error's table (pgconn.PgError.TableName), which the store's
-- pools log once for each statement it ends (store.WithGuardLog). Each table's trigger function
-- passes it the document's id and TG_TABLE_NAME, which exists only inside a trigger function.
--
-- It guards by write, not by whole row:
--
--   - doc_updates, doc_snapshots, doc_checkpoints, artifact_versions, document_block_texts and
--     document_indexed_versions: every insert, update and delete.
--   - document_blocks: an insert, a delete, and an update of the columns a build computes from its
--     own read of the document.
--   - block_refs: an insert, a delete, and an update of created_version, to_types or the node
--     columns; source_seq, a position copied from the tuple store, is left out.
--   - refs, a document's mention rows (from_kind 'artifact'): an insert, a delete, and an update
--     that sets excerpt_version to a number, the record of a document's excerpts. Setting it null
--     owes the row, as the stale-excerpt marking does for 100 documents in a transaction, and
--     passes.
--   - embeddings, a document's windows (kind 'document_block'): an insert, a delete, and an update
--     of a window's text, hash, covers or project.
--   - embedding_window_states of a document (kind 'document_block'): every insert, update and
--     delete.
--   - document_block_versions: an insert or an update that writes a version number. One that
--     writes none, or keeps the number it holds, marks the document owed and passes, as the
--     owed-mark upserts do (docs' oweDocumentIndexStatement, refs.RebuildMarkStatement).
--
-- Queues, owed marks, claim and vector columns and rows copied from stored rows are left out: the
-- search-item and term queues, doc_compaction_owed, doc_settlements_pending, block_grammar_owed,
-- the refs_*_owed tables, reference_excerpt_freshness, reference_excerpt_owed, an embedding's
-- claim and vector, the whole-text embeddings row, meaning_vectors, question revisions,
-- document_search, the coverage counts and the check-states owed. Builds write those in batches
-- over many documents, and one refused row would stall them all.
--
-- The triggers are plain, as 20261115200014_owner_lock_legacy_gate's are: a session in replica
-- mode (session_replication_role) runs none of them. Every name is written with its schema, and
-- every function the guard calls with pg_catalog: the functions run under the caller's
-- search_path, and a login that can create objects in schema public must not be able to put a
-- name of its own ahead of these.
--
-- Ships no down script: this guard stays through a rollback, and an operator never drops it; the
-- rollback section `docs/rollbacks/sections/rolling-back-lists-in-typed-blocks.md` says why.
--
-- Locks: each CREATE TRIGGER takes SHARE ROW EXCLUSIVE on its table and holds it until the
-- migration commits, so that table's writes wait until then; reads do not. The migration runs in
-- one transaction and so holds each table's lock while it waits for the next. lock_timeout is
-- 500 ms, below deadlock_timeout, so where a writer holds one table and waits for another this
-- migration holds, the migration gives up first, applying nothing, and the runner applies it
-- again (pgmigrate's RetryLockTimeouts), rather than the deadlock check ending the writer.
set local lock_timeout = '500ms';

create function public.dispatch_storage_guard_refuses(artifact pg_catalog.uuid, guarded_table text)
returns void language plpgsql as $$
declare
  read_floor integer;
  declared integer;
begin
  select f.read_version into read_floor from public.document_read_floors f where f.artifact_id = artifact;
  if read_floor is null then
    return;
  end if;
  declared := coalesce(nullif(pg_catalog.current_setting('dispatch.schema_version', true), ''), '0')::integer;
  if declared < read_floor then
    raise exception 'dispatch: storage guard: declared schema version % is below the document''s read floor %', declared, read_floor
      using errcode = 'DSG01', table = guarded_table;
  end if;
end $$;

-- The trigger function of each table whose rows name their document in artifact_id.
create function public.dispatch_storage_guard_artifact_id() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    perform public.dispatch_storage_guard_refuses(old.artifact_id, tg_table_name);
    return old;
  end if;
  perform public.dispatch_storage_guard_refuses(new.artifact_id, tg_table_name);
  return new;
end $$;

-- The document a text key names, or null for a key that is no artifact id: those three tables
-- also hold rows keyed by other ids, which no read floor names, and a cast would refuse them.
create function public.dispatch_storage_guard_document(key text) returns pg_catalog.uuid
language plpgsql immutable as $$
begin
  if key operator(pg_catalog.~) '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$' then
    return key::pg_catalog.uuid;
  end if;
  return null;
end $$;

-- A mention row of refs names its document in from_id, the artifact's id as text.
create function public.dispatch_storage_guard_refs() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    perform public.dispatch_storage_guard_refuses(public.dispatch_storage_guard_document(old.from_id), tg_table_name);
    return old;
  end if;
  perform public.dispatch_storage_guard_refuses(public.dispatch_storage_guard_document(new.from_id), tg_table_name);
  return new;
end $$;

-- A document's window is `<artifact id>#<n>` (embeddings_enqueue_window, 20261102233625).
create function public.dispatch_storage_guard_embeddings() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    perform public.dispatch_storage_guard_refuses(public.dispatch_storage_guard_document(pg_catalog.split_part(old.id, '#', 1)), tg_table_name);
    return old;
  end if;
  perform public.dispatch_storage_guard_refuses(public.dispatch_storage_guard_document(pg_catalog.split_part(new.id, '#', 1)), tg_table_name);
  return new;
end $$;

-- A document's window state names it in owner_key, the artifact's id as text.
create function public.dispatch_storage_guard_embedding_window_states() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    perform public.dispatch_storage_guard_refuses(public.dispatch_storage_guard_document(old.owner_key), tg_table_name);
    return old;
  end if;
  perform public.dispatch_storage_guard_refuses(public.dispatch_storage_guard_document(new.owner_key), tg_table_name);
  return new;
end $$;

create trigger dispatch_storage_guard before insert or update or delete on public.doc_updates
  for each row execute function public.dispatch_storage_guard_artifact_id();
create trigger dispatch_storage_guard before insert or update or delete on public.doc_snapshots
  for each row execute function public.dispatch_storage_guard_artifact_id();
create trigger dispatch_storage_guard before insert or update or delete on public.doc_checkpoints
  for each row execute function public.dispatch_storage_guard_artifact_id();
create trigger dispatch_storage_guard before insert or update or delete on public.artifact_versions
  for each row execute function public.dispatch_storage_guard_artifact_id();

create trigger dispatch_storage_guard before insert or delete on public.document_blocks
  for each row execute function public.dispatch_storage_guard_artifact_id();
create trigger dispatch_storage_guard_update
  before update of type, text_sha256, excerpt, changed_version, changed_at, node_id, node_kind, node_address, parent_block_id
  on public.document_blocks
  for each row execute function public.dispatch_storage_guard_artifact_id();

create trigger dispatch_storage_guard before insert or update or delete on public.document_block_texts
  for each row execute function public.dispatch_storage_guard_artifact_id();
create trigger dispatch_storage_guard before insert or update or delete on public.document_indexed_versions
  for each row execute function public.dispatch_storage_guard_artifact_id();

create trigger dispatch_storage_guard before insert or delete on public.block_refs
  for each row execute function public.dispatch_storage_guard_artifact_id();
create trigger dispatch_storage_guard_update
  before update of created_version, to_types, from_node, node_kind, node_address on public.block_refs
  for each row execute function public.dispatch_storage_guard_artifact_id();

-- A trigger on both insert and delete may read neither new nor old in its condition, so each has
-- its own.
create trigger dispatch_storage_guard_insert before insert on public.refs
  for each row when (new.from_kind = 'artifact') execute function public.dispatch_storage_guard_refs();
create trigger dispatch_storage_guard_delete before delete on public.refs
  for each row when (old.from_kind = 'artifact') execute function public.dispatch_storage_guard_refs();
create trigger dispatch_storage_guard_update before update of excerpt_version on public.refs
  for each row when (new.from_kind = 'artifact' and new.excerpt_version is not null)
  execute function public.dispatch_storage_guard_refs();

create trigger dispatch_storage_guard_insert before insert on public.embeddings
  for each row when (new.kind = 'document_block') execute function public.dispatch_storage_guard_embeddings();
create trigger dispatch_storage_guard_delete before delete on public.embeddings
  for each row when (old.kind = 'document_block') execute function public.dispatch_storage_guard_embeddings();
create trigger dispatch_storage_guard_update before update of text_snapshot, content_hash, covers, project_key on public.embeddings
  for each row when (new.kind = 'document_block') execute function public.dispatch_storage_guard_embeddings();

create trigger dispatch_storage_guard_insert before insert on public.embedding_window_states
  for each row when (new.kind = 'document_block') execute function public.dispatch_storage_guard_embedding_window_states();
create trigger dispatch_storage_guard_delete before delete on public.embedding_window_states
  for each row when (old.kind = 'document_block') execute function public.dispatch_storage_guard_embedding_window_states();
create trigger dispatch_storage_guard_update before update on public.embedding_window_states
  for each row when (new.kind = 'document_block') execute function public.dispatch_storage_guard_embedding_window_states();

create trigger dispatch_storage_guard_insert before insert on public.document_block_versions
  for each row when (new.version is not null or new.store_version is not null)
  execute function public.dispatch_storage_guard_artifact_id();
create trigger dispatch_storage_guard_update before update on public.document_block_versions
  for each row when (
    (new.version is not null and new.version is distinct from old.version)
    or (new.store_version is not null and new.store_version is distinct from old.store_version))
  execute function public.dispatch_storage_guard_artifact_id();
