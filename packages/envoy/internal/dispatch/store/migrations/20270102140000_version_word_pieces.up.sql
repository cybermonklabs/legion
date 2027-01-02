-- 20270102140000_version_word_pieces.up.sql: the pieces that the search words of a folded version are made of.
--
-- word_pieces names pieces of the version's section (artifact_version_sections), and word_starts says how many places stand
-- before each. Both are null for a version that keeps its own list in artifact_versions.search, which each version does when
-- this file runs, and for a version that is a file. The columns have no default, so no stored row is rewritten.
--
-- Locks: ACCESS EXCLUSIVE on artifact_version_forms. The file waits at most 500 ms for it, and the runner tries again. A
-- server of the release before names neither column and goes on writing its rows.
set local lock_timeout = '500ms';
alter table public.artifact_version_forms
  -- squawk-ignore prefer-bigint-over-smallint
  add column word_pieces smallint[],
  -- squawk-ignore prefer-bigint-over-smallint
  add column word_starts smallint[];
grant select (word_pieces, word_starts) on public.artifact_version_forms to dispatch_reader;
