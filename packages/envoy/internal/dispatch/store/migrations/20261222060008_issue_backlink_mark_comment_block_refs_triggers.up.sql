-- 20261221090008_issue_backlink_mark_comment_block_refs_triggers.up.sql — the four triggers
-- that mark each write of comment_block_refs for the issue's backlink count kept in the
-- background: after insert, after update and after delete, for each statement, with the
-- statement's transition rows, each running issue_backlink_mark_comment_block_refs(), and before
-- truncate, running issue_backlink_mark_truncate(), functions 20261221090000 creates, whose
-- header says what a mark holds.
--
-- Locks: every statement here is a `set` or a `create trigger`, so no row of any existing table
-- is read or rewritten. `create trigger` takes SHARE ROW EXCLUSIVE on comment_block_refs
-- alone (waits for writers only, never for readers), under a 500ms `lock_timeout`, and this
-- migration locks no other existing table: each counted relation's triggers are a migration
-- of their own, 20261221090001 to 20261221090014 in the store's lock order, for the reason
-- 20261221090000's "What it locks" gives.
set local lock_timeout = '500ms';

create trigger issue_backlink_mark_comment_block_refs_insert after insert on public.comment_block_refs
  referencing new table as new_rows
  for each statement execute function public.issue_backlink_mark_comment_block_refs();
create trigger issue_backlink_mark_comment_block_refs_update after update on public.comment_block_refs
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.issue_backlink_mark_comment_block_refs();
create trigger issue_backlink_mark_comment_block_refs_delete after delete on public.comment_block_refs
  referencing old table as old_rows
  for each statement execute function public.issue_backlink_mark_comment_block_refs();
create trigger issue_backlink_mark_comment_block_refs_truncate before truncate on public.comment_block_refs
  for each statement execute function public.issue_backlink_mark_truncate();
