-- replaces: 20261206125702_merge_window_passes_mint_retry.up.sql sha256:782b8777b2aa213674f2d3b671aa2e74f58eea358366263cca51d11342c36342
-- When the merge window's evaluator may mint a repository's check token again, and the unread gap
-- whose one give-way mint was already tried: every replica reads both, so a refused mint holds the
-- repository's next fresh mint on every replica, and the give-way bound lets exactly one mint
-- through each gap. retry_at keeps its meaning, the same input's publication retry. Additive: the
-- release before names its columns of merge_window_passes and never reads either of these, and a
-- nullable column with no default is a catalog change that rewrites no row.
--
-- The two timestamptz columns are mint_retry_at and mint_give_way_since
-- (internal/dispatch/mergewindow). A row the earlier build writes leaves both as they were;
-- rollback is the image alone. The catalog change holds merge_window_passes ACCESS EXCLUSIVE
-- for its catalog write.
-- replaces: 20261206125702_merge_window_passes_mint_retry.up.sql sha256:27c0fd8e3276e55c33c512e2a8b752199b3ac6d0e7df0959dee5939b8434d3c4

alter table merge_window_passes add column mint_retry_at timestamptz, add column mint_give_way_since timestamptz;
