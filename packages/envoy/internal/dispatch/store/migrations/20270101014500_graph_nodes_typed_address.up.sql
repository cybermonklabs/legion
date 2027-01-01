-- pgmigrate:non-transactional
-- The decisions and the readings of one document, which each edit of its text reads under the lock.
-- text_pattern_ops makes the addresses of a document one range in every collation, and serves an equality too.
-- The kind is a column: as a condition it leaves Postgres, where it has no statistics, to take the primary key for it.
create index concurrently if not exists graph_nodes_typed_address
    on public.graph_nodes (kind, id text_pattern_ops) where supertag in ('decision', 'reading');
