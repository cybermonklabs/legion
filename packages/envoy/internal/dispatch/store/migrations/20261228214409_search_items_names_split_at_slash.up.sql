-- pgmigrate:statement-timeout 10m
-- 20261228214409_search_items_names_split_at_slash.up.sql
--
-- store.SearchNameWords now splits a name at '/' too, as it splits at '-', '_', '.' and white
-- space, because PostgreSQL's parser reads "dispatch/legion/envoy" as one token: a title that
-- wrote Dispatch/Legion/Envoy matched none of the three words in the title list. The builds before
-- this one wrote search_items.name with each '/' kept, and an item's row is written again only when
-- the item is, so this migration writes those names as this build writes them.
--
-- A stored name holds the words SearchNameWords made, joined by one space, and none of them holds
-- white space. So putting one space for each run of '/' and spaces, and trimming the ends, gives
-- the name this build writes for every issue (store.SearchNameOfIssue). A document's name is its
-- name's words, then its slug's words where they differ (store.SearchNameOfDocument), and a slug
-- holds no '/': where splitting the name's words at '/' makes them its slug's words, as
-- "plans/rollout.md" with slug plans-rollout-md does, the result is that list twice, which this
-- build writes once, so the update keeps the first half. Where a document's own words repeat so
-- that the two parts read as one list twice, it keeps half too; every word is still there, and the
-- document's next write writes its name in full.
--
-- It writes name alone, and only on the rows whose name holds a '/', each of which it changes. On
-- production about 6,000 of 1.4 million rows hold one: 181 of 40,320 in a 3 percent sample. The
-- rows are issues: 7,043 of the 30,293 issue titles that the Dispatch API answered on 2026-12-28
-- hold a '/', and none of the 2,331 documents of 395 issues drawn at random from them did.
--
-- Its cost is the indexes: name is indexed, so no updated row is heap-only, and each new row
-- version enters every index of search_items, among them the GIN index on search and the bm25
-- indexes on text, which read the whole text again. On a scratch copy (PostgreSQL 18,
-- pg_textsearch 1.5.1, every index of store.SearchIndexes), 7,043 issue rows of about 6.9 KB of
-- text and 823 lexemes each took 162 s and wrote 5.7 GB of WAL, and 228 s and 8.0 GB on a fourth
-- run over the same rows, after three rolled-back runs had left their row versions there; without
-- the GIN and the two bm25 text indexes an issue's row enters, 2.4 s. The bound above is more than
-- twice the longer run, so a disk slower than that copy's local one still writes the WAL inside
-- it. The name's triggers do no work: the word counts' update trigger counts only rows whose
-- search or project_key changed, and the BM25 terms' trigger runs on a change of text.
--
-- Locks: the search items lock first, as every writer of search_items takes it
-- (store.lockSearchItemsQuery), which waits for the worker's batch in flight; then ROW EXCLUSIVE on
-- search_items, which no read or write waits on, and a lock on each row it changes. Until it
-- commits, every worker batch, the BM25 counts fill and the search word counts walk wait for the
-- search items lock, so an item written meanwhile reaches search when it commits, and a concurrent
-- index build of search_items waits for its snapshot. A search waits only where no worker runs and
-- it drains the queue itself.
--
-- During a roll the release before serves beside this one, and its worker writes a name with each
-- '/' kept for each item written meanwhile that its batch takes, as after a rollback to it. Such a
-- row reads as every row did before this release, and the item's next write that this release's
-- worker takes writes its name split. The release before reads split names as it reads any name,
-- but keeps a '/' in its own query's words, so while it serves, a query that writes "a/b" does not
-- find a split name "a b" in its title list.
--
-- No down file: a name split at '/' is the name this build and every later one writes.
select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0);

update search_items s
   set name = (select case
                        when s.kind = 'document' and halves.words = halves.half || ' ' || halves.half then halves.half
                        else halves.words
                      end
                 from (select split.words, left(split.words, (length(split.words) - 1) / 2) as half
                         from (select btrim(regexp_replace(s.name, '[/ ]+', ' ', 'g')) as words) split) halves)
 where strpos(s.name, '/') > 0;
