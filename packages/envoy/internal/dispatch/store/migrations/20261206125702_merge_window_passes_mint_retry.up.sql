-- replaces: 20261206125702_merge_window_passes_mint_retry.up.sql sha256:782b8777b2aa213674f2d3b671aa2e74f58eea358366263cca51d11342c36342
-- When the merge window's evaluator may mint a repository's check token again, and the unread gap
-- whose one give-way mint was already tried: every replica reads both, so a refused mint holds the
-- repository's next fresh mint on every replica, and the give-way bound lets exactly one mint
-- through each gap. retry_at keeps its meaning, the same input's publication retry. Additive: the
-- release before names its columns of merge_window_passes and never reads either of these, and a
-- nullable column with no default is a catalog change that rewrites no row.
--
-- Migration `20261206125702_merge_window_passes_mint_retry` adds
-- `merge_window_passes.mint_retry_at` and `merge_window_passes.mint_give_way_since`, both
-- `timestamptz`, nullable and with no default: when the evaluator may mint a repository's check
-- token again, which every replica reads, and the start of the unread gap whose one give-way mint
-- was tried (internal/dispatch/mergewindow).
-- It is additive: the release before names its columns of the table and reads neither, so the two
-- roll side by side, a row that release writes leaves both as they were, and rolling back past it
-- is an image rollback alone.
-- A nullable column with no default is a catalog change that rewrites no row and holds
-- `merge_window_passes` `ACCESS EXCLUSIVE` for milliseconds; its census answers `0`.

alter table merge_window_passes add column mint_retry_at timestamptz, add column mint_give_way_since timestamptz;
