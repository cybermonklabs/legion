-- replaces: 20261205120502_merge_window_passes_watched_at.up.sql sha256:9d78abdc2ec48bc542ed02063e1a2e36b32ba39fc04bf7ff194ebcabd1f34cf7
-- When the merge window's evaluator began reading each repository: the first replica's first pass
-- of it creates the row with its own time, and no later write moves it. Every replica counts a
-- never-read repository's 15 minutes (mergewindow.GitHubReadBound) from this one stored time, and
-- names it in the give-way's title, so two replicas post the same verdict. An existing row gets
-- the migration's time, which can only delay a give-way. Additive: the release before names its
-- columns of merge_window_passes and never reads this one, and now() is a stable default, which
-- Postgres stores once in the catalog, so the add rewrites no row.
--
-- watched_at is timestamptz not null default now(). The first insert can be the pending upsert,
-- recordMintRetry or beginGiveWayMint. Rollback is the image alone. The catalog change holds
-- merge_window_passes ACCESS EXCLUSIVE for its catalog write.
-- replaces: 20261205120502_merge_window_passes_watched_at.up.sql sha256:a1175a3947991a74c92a7c24044c52186249483ea1b2e8ffc4c97e20bc3ee8e0

alter table merge_window_passes add column watched_at timestamptz not null default now();
