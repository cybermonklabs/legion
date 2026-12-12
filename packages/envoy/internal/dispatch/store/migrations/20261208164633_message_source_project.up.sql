-- Internal source metadata for conversation-only messages that carry project text.
-- Ordinary direct messages retain null. Replies copy their parent's source, and each send or
-- queued retry checks current recipient admission and chooses the project's current transport.
-- No public JSON field and no issue card is introduced.
-- A nullable column without a default or constraint is catalog-only: no row is read or rewritten.
-- One counted ACCESS EXCLUSIVE lock on messages; its measured drain bound is the existing
-- messages allowance in store's migration lock inventory. The old build ignores the column,
-- so the rolling release and an image rollback leave its reads and writes unchanged.
set local lock_timeout = '16s';
alter table public.messages add column source_project text;
