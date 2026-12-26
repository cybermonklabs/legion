-- pgmigrate:non-transactional
-- An assigned comment address has only one physical message attempt, independently witnessed
-- beside the unchanged legacy primary key. Unassigned original rows stay outside the index.
-- Concurrent construction permits ordinary delivery reads and writes; conflicting witnesses
-- refuse the build and require correction, never pruning or renumbering.
create unique index concurrently if not exists message_deliveries_comment_witness
  on public.message_deliveries (message_id, comment_target, comment_attempt)
  where comment_target is not null and comment_attempt is not null;
