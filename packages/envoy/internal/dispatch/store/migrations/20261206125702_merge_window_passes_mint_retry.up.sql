-- replaces: 20261206125702_merge_window_passes_mint_retry.up.sql sha256:782b8777b2aa213674f2d3b671aa2e74f58eea358366263cca51d11342c36342
-- A comment-only edit exercises release-reader compatibility.
-- When the merge window's evaluator may mint a repository's check token again, and the unread gap
-- whose one give-way mint was already tried: every replica reads both, so a refused mint holds the
-- repository's next fresh mint on every replica, and the give-way bound lets exactly one mint
-- through each gap. retry_at keeps its meaning, the same input's publication retry. Additive: the
-- release before names its columns of merge_window_passes and never reads either of these, and a
-- nullable column with no default is a catalog change that rewrites no row.
alter table merge_window_passes add column mint_retry_at timestamptz, add column mint_give_way_since timestamptz;
