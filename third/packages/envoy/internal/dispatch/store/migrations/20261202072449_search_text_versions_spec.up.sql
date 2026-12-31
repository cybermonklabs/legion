-- replaces: 20261202072449_search_text_versions_spec.up.sql sha256:31977d88eb84b8fe93036cb3471661784c7baa6ac1146f84b97ab34f38894c01
-- replaces: 20261202072449_search_text_versions_spec.up.sql sha256:a3b710217794bd1d0965a50e53c98b9bcf4267e2def490f4de87224aa951ac48
-- replaces: 20261202072449_search_text_versions_spec.up.sql sha256:a83925993c97b176bbf68e512fc109db5ebbe9f9ac1ebca5f9d8ce3c3a8d804f
-- replaces: 20261202072449_search_text_versions_spec.up.sql sha256:286614618bffdf66bf1db290cfd4c03f9ebdc86d5c2f58a429d275e75db37a4d
-- Before rolling back past migration `20261202072449_search_text_versions_spec` to a build before
-- it, run `envoy-dispatch keyword-versions-restore`, and roll back only once it reports none left:
-- the keyword fill's pass of this build stores a replaced issue version's spec vector once
-- (`search_text_versions_spec` marks such a row `'version'`), and a build before the migration
-- reads that stored vector as the version's whole one (processes.EarlierKeywordSpecVectors).
-- The command writes each such row whole again, `ts_filter(search, '{a}') ||
-- setweight(artifact_versions.search, 'C')`, which is what this build reads it as, and deletes its
-- mark in the same statement, so no read sees a narrowed row without its mark.
-- A `'version'` mark whose `fill_token` is not the cursor row's, which a fill of the release
-- before this one leaves where it empties the table for a reset log, it deletes and writes no row,
-- as `store.TextVersions` reads that row whole as it stands.
-- It works in batches of at most 200 rows and 2 MB of vectors, each one transaction with the
-- pass's `lock_timeout` of 1 s and statement bound, resting as long as each batch ran, and then
-- deletes every `'row'` mark, those of another token among them.
-- A row whose spec version's vector is gone (`artifact_versions.search` null), or whose rebuilt
-- whole vector's parts reach the pass's 1,000,000-byte size guard (`pg_column_size(head) +
-- pg_column_size(spec) >= 1000000`, which only a change of the spec version's stored vector since
-- the pass compared it makes: an update of its `markdown`, which the trigger
-- `artifact_versions_search` follows, or a write of the vector past that trigger), keeps its
-- narrowed vector and its mark, and the command names the first ten such rows in `failed_rows` and
-- exits 1.
-- Each batch first locks the fill's cursor row, as a batch of the pass does, so it waits for a
-- batch of the pass under way, which may have read the fleet just before a process of an earlier
-- build started, and then reads the marks that batch wrote; a batch that waits longer than 1 s
-- fails, and the command can be run again.
-- Each batch then reads the fleet and writes nothing while a live process of this build serves and
-- no process of an earlier build is in the fleet, since that process's pass would narrow again
-- what the batch writes:
-- start a process of the build you roll back to first, whose row at 0 holds every pass of this
-- build (processes.EarlierKeywordSpecVectors), or stop every process, then run the command.
-- A run stopped anywhere leaves each row whole and unmarked or narrowed and marked, so it can be
-- run again at any time.
--
-- ```bash
-- envoy-dispatch keyword-versions-restore   # the rollback: write every narrowed issue version
-- # whole again; exit 1 naming any it could not
-- ```
--
-- It needs `DATABASE_URL`, which it opens and migrates as `backfill-files` does, and prints
-- `keyword-versions-restore: written=<n> failed=<n> stale=<n>`, with `failed_rows=` naming the
-- first ten rows it left; where it refuses or stops, it prints a second line that says why
-- (`refused:` or `stopped:`).
-- `stale` counts the marks of another token than the cursor row's, of both kinds, that it deleted
-- and wrote no row for, which a reset by a fill of the release before this one leaves, and is 0
-- where none did.
create table search_text_versions_spec (
    id text not null,
    event_seq integer not null,
    spec_vector text not null check (spec_vector in ('row', 'version')),
    spec_vector_bytes integer,
    fill_token uuid not null,
    primary key (id, event_seq)
);

alter table search_text_versions_fill
  add column token uuid not null default gen_random_uuid();

create table server_process_keyword_spec_vectors (
    instance uuid primary key,
    keyword_spec_vectors integer not null
);
