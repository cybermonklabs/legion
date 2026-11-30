-- The copy's current vector set when it is a set of the new store (dispatch://INFRA-5538, RC4):
-- the build's identity written on its catalog row or, for a forced whole embedding, the set
-- deleted. corpus-copy.sh (--rewrite-identity, --force-embedding) runs these statements at the
-- restore, and the copy Job (scripts/search-measure/copy_run_job.py, REWRITE_SQL) before each build
-- it writes an identity for. Each caller runs them inside its own transaction, beside its write of
-- the embeddings store, with session_replication_role = replica and two psql variables: identity,
-- the build's embedder identity, and forced, true for a forced whole embedding.
--
-- The catalog stores no role, so the copy's current set is the set that the newest row of
-- embedding_set_moves names as to_set_id, where that set's catalog row is a live row of the new
-- store. Otherwise it is the embeddings store's set, whose identity is embedder_active's and which
-- the caller's write of embeddings covers, and these statements change nothing. A night without the
-- catalog's tables leaves them empty, so it has no such set, and a schema migrated before the
-- catalog existed (a copy restored with the migrations of a main before it) has no tables to read.
--
-- The identity write lets the build's registration (vectorsets.Register) take the set's row and
-- serve its vectors, rather than make a new row and embed the whole copy into it. A forced whole
-- embedding deletes the set's catalog row and everything the set holds: its rows, its owed marks,
-- its counts and its own indexes, which the index function names embedding_set_rows_<id>_<name>
-- (vectorsets.IndexStatements). So the build registers a new set and embeds the whole copy into
-- it. No other set changes. corpus-copy.sh sets the catalog's id sequence past the restored ids,
-- so a new set never takes the deleted id, which the rows of embedding_set_moves keep as history.
SELECT to_regclass('public.embedding_sets') IS NOT NULL AS copy_has_catalog
\gset
\if :copy_has_catalog
CREATE TEMP TABLE copy_current_set ON COMMIT DROP AS
SELECT s.id FROM public.embedding_sets s
WHERE s.id = (SELECT m.to_set_id FROM public.embedding_set_moves m
              ORDER BY m.moved_at DESC, m.to_set_id DESC LIMIT 1)
  AND s.store = 'embedding_set_rows' AND s.dropped_at IS NULL;
UPDATE public.embedding_sets SET identity = :'identity'
WHERE id IN (SELECT id FROM copy_current_set) AND NOT :'forced'::boolean;
SELECT format('DROP INDEX public.%I', c.relname)
FROM copy_current_set s
JOIN pg_class c ON c.relname LIKE 'embedding\_set\_rows\_' || s.id || '\_%'
JOIN pg_index i ON i.indexrelid = c.oid AND i.indrelid = 'public.embedding_set_rows'::regclass
WHERE :'forced'::boolean
\gexec
DELETE FROM public.embedding_set_rows
WHERE set_id IN (SELECT id FROM copy_current_set) AND :'forced'::boolean;
DELETE FROM public.embedding_windows_owed
WHERE set_id IN (SELECT id FROM copy_current_set) AND :'forced'::boolean;
DELETE FROM public.embedding_set_count_deltas
WHERE set_id IN (SELECT id FROM copy_current_set) AND :'forced'::boolean;
DELETE FROM public.embedding_set_counts
WHERE set_id IN (SELECT id FROM copy_current_set) AND :'forced'::boolean;
DELETE FROM public.embedding_sets
WHERE id IN (SELECT id FROM copy_current_set) AND :'forced'::boolean;
\endif
