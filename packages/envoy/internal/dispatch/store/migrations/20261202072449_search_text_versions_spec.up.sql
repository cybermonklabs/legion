-- 20261202072449_search_text_versions_spec.up.sql
-- replaces: 20261202072449_search_text_versions_spec.up.sql sha256:31977d88eb84b8fe93036cb3471661784c7baa6ac1146f84b97ab34f38894c01
-- replaces: 20261202072449_search_text_versions_spec.up.sql sha256:a3b710217794bd1d0965a50e53c98b9bcf4267e2def490f4de87224aa951ac48
--
-- An issue version of the keyword table (search_text_versions, migration
-- 20261120021308) stores its spec's vector once. An issue version's vector is its key and title at
-- weight A and the text of its spec version at weight C, and the spec version's own vector is
-- already stored in artifact_versions.search, the row its spec_artifact_id and spec_version name
-- (av below). The keyword fill (internal/dispatch/textversions) writes every new issue version
-- whole and marks none, so an issue's latest version is always whole and unmarked. The fill's
-- background pass (runner.specVectors in internal/dispatch/textversions/specvectors.go) narrows each issue version that a later version of the same issue has replaced:
-- where the row's whole vector equals ts_filter(search, '{a}') || setweight(av.search, 'C') byte for
-- byte, it stores ts_filter(search, '{a}') || strip(av.search) in its place (the key and the title
-- with their positions, and the spec's lexemes without positions, which the GIN index still holds)
-- and marks the row 'version'; any other replaced issue version it marks 'row' and leaves whole.
-- store.TextVersions.SQL() gives a 'version' row's whole vector back as its search column,
-- ts_filter(search, '{a}') || setweight(av.search, 'C'), the value the pass proved equal, and the
-- stored vector as its match_search column.
--
-- This is the narrowing case of 20261120021308's three permitted updates: re-read, narrowing and
-- restoration. The pass updates a replaced issue version once when it narrows it.
-- Its "a version of an unchanged item equals that column" still holds of the rows, since an unchanged item's version is its latest,
-- which the pass never narrows; a narrowed row's search equals no item's column. An issue's spec
-- version cannot go from under a 'version' row: a primary document keeps is_primary for good and
-- cannot be removed. A version's stored vector changes where its markdown is updated, which the
-- trigger artifact_versions_search follows, or where the vector is written past that trigger.
--
-- search_text_versions_spec holds one row for each issue version the pass examined:
--
--   id                 the issue's key, as the version's row of search_text_versions holds it.
--   event_seq          the version's event_seq: with id, it names that row, whose kind is 'issue'.
--   spec_vector        'version' for a row whose search holds ts_filter(whole, '{a}') ||
--                      strip(av.search) in place of its whole vector, or 'row' for one the pass
--                      left whole: its vector does not recompose, or its version names no spec
--                      version or one with no markdown. The check below holds it to those two.
--   spec_vector_bytes  for a 'version' row, the bytes of the av.search it was compared with
--                      (pg_column_size, which reads the TOAST pointer and no TOAST value), which
--                      a later sweep reads again to name a row whose spec vector changed or went.
--                      Only a 'version' row names a vector, so only its value is read.
--   fill_token         the token of the fill's cursor row the pass wrote the mark under
--                      (search_text_versions_fill.token, below).
--
-- The table carries no foreign key, as the keyword table carries none (20261120021308): a mark
-- names a version that is history, and search_text_versions holds rows.
--
-- search_text_versions_fill (20261120021308) gains token, which each new cursor row takes from the
-- column's default, gen_random_uuid(): the row a fill writes where it finds none and the row it
-- writes again where it finds the log reset, that of the release before this one included, whose
-- insert names its columns (id, event_id, holder, rules) and not token. That release's fill knows
-- no mark: where it finds the log reset it deletes the rows of search_text_versions and the cursor
-- row, writes the cursor row again and fills the table again, and leaves each mark, keyed by a row
-- of the table it emptied. The table it fills holds whole rows, and one under such a key may not
-- recompose from its spec version, so a 'version' mark beside it would give a search that is no
-- vector of its row, and a restore would write that vector into it. A mark counts only while its
-- fill_token is the cursor row's token: store.TextVersions.SQL() reads a row whose mark carries
-- another token as an unmarked one, the restore (envoy-dispatch keyword-versions-restore) deletes
-- such a mark, writes no row and counts it, and the first batches of each first sweep of the pass
-- delete such marks, at most 5,000 a batch, before any batch marks a row, and log how many.
-- A reset of this release's fill deletes every mark itself.
--
-- A search at a past time matches match_search through the GIN index by the query's words alone
-- (api/search_as_of.go, searchAsOfQueryWords): the query's querytree with each phrase operator
-- made &, which holds lexemes, & and | and no negation. A narrowed row's stored vector holds the
-- same lexemes as its whole vector, so it answers the words alone as its whole vector does. The
-- search keeps and ranks the rows whose whole vector, search, matches the query. It tests a query
-- whose querytree is T, which holds no part the index can answer, on search alone.
--
-- server_process_keyword_spec_vectors holds one row per server process of a build that registers
-- how it reads the keyword table's issue versions, keyed by its instance
-- (server_processes.instance): keyword_spec_vectors, 1 for a process whose build reads a narrowed
-- row whole, through store.TextVersions.SQL() (processes.KeywordSpecVectors). processes.admit
-- writes the row in the same statement as the process's server_processes row, and deregistration
-- and prune delete both in one statement. A server_processes row with no row here reads as 0, as a
-- row at 0 does: a process of an earlier build, which reads search_text_versions.search as each
-- version's whole vector. The pass narrows nothing while such a process is in the fleet
-- (processes.EarlierKeywordSpecVectors): such a build would rank a narrowed row's spec words at 0
-- and miss its phrases.
--
-- The table has no foreign key to server_processes: adding one takes SHARE ROW EXCLUSIVE on
-- server_processes, which waits on the heartbeats. Where an earlier build deletes a
-- server_processes row, that process's row here stays, and readers ignore it, since each reads
-- from live server_processes rows.
--
-- The release before this one names neither of the two new tables nor the new column: its
-- registration writes no row in server_process_keyword_spec_vectors, so its process reads as 0,
-- and its insert into search_text_versions_fill names its columns and not token, so its row takes
-- a new token. No statement here names search_text_versions, over 1 GiB in production, whose
-- shape and rows stay as they are, or server_processes, which Dispatch reads on every page: the
-- migration takes no lock on it. The new tables hold no row. token's default is volatile, so
-- PostgreSQL rewrites search_text_versions_fill, which holds the cursor row or none, to give that
-- row its token: a rewrite of one row at most, under ACCESS EXCLUSIVE until the migration commits,
-- so a batch of the fill (which waits 5 s at most for its lock) and a read of the cursor row wait
-- for the migration's last statements and no longer. No value a row holds is refused or changed.
-- The identifier is the UTC moment this file was created, as every
-- migration past the numbered series is named.
-- replaces: 20261202072449_search_text_versions_spec.up.sql sha256:a83925993c97b176bbf68e512fc109db5ebbe9f9ac1ebca5f9d8ce3c3a8d804f
--
-- The replaced text registered the same fact in server_processes.keyword_spec_vectors, integer not
-- null default 0, whose ALTER TABLE takes ACCESS EXCLUSIVE on server_processes behind every reader
-- and writer. A database that ran that text keeps the unused column, and migration 20261206134926
-- creates server_process_keyword_spec_vectors for it.
--
-- The relation reads the cursor row's token once per statement. Marks are a separate table because
-- adding a column to search_text_versions would take ACCESS EXCLUSIVE on that large table.
--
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
