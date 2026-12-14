// Package vectorsets manages Dispatch's vector set catalog, the sets each configured embedder
// fills, the set search reads, and the indexes and coverage counts of restored sets.
//
// A vector set contains one embedder identity's vectors at one text version and one size. The
// embeddings table holds one set at text version 1 and 1,536 dimensions, whose identity is
// embedder_active's. Its existing statements, indexes and counts still apply. embedding_set_rows
// holds every other set, named in embedding_sets by identity and text version, with indexes built
// at run time because the size is known only when a process registers it.
//
// [Register] selects the catalog row for each configured embedder and refuses a size that differs
// from a stored set's size. [Sets] keeps the registered sets and their search state behind an
// atomic pointer. Each search and related-item check uses one [Sets.Snapshot] for its query
// embedder, statement and similarity floor, including a request that meets a move in flight.
// A search at a past time uses the set search reads now and finds only vectors embedded before
// its cut. Changing the set does not change the title and whole spec the answerer reads for an
// issue hit (api/going_items.go).
//
// # Filling and switching
//
// [MarkOwners] starts the window backfill, [BuildIndexes] builds the indexes that
// [IndexStatements] declares, and [RecountUncounted] supplies counts after a restore that fired
// no triggers. [Fold] records a filled set. [Move] checks that the next set is ready, has no
// lacking item, has at least the current set's items of each kind and no more failed items in
// total, and holds a row of each item the current set counts whose source search still reads,
// then records the move and notifies [MovedChannel]. Its statement also rechecks owed windows and
// index validity, since a later rename or retitle can owe more work after the fill. The check of
// each item reads every key of both sets, so it runs only once the counts hold the move, and
// while an item it found missing still lacks its row, each fold probes those items alone; only
// the check itself records the move. embedqueue's fold runs [Move] behind a savepoint under a
// bound of its own, and a check that runs past it rolls back to the savepoint, keeps the items
// Move held, and leaves the fold's counts to commit.
// [Sets.Follow] and the counts loop's reload make each process read that move.
//
// Search then reads the next set with its embedder and floor, but both configured sets continue
// receiving writes. The coverage report's own fields still count the configured current set;
// its next member counts the next set separately, even after search has moved.
//
// Present-time meaning reads use the same arms for either store: issues, asks and messages have
// per-kind vector indexes; comment and document hits come from keywords alone. [IndexStatements]
// defines the shared index shape. Both sets' vectors and indexes occupy storage until [Drop]
// removes the old set.
//
// # Rolling a deployment
//
// Each process records the sets its embedders fill in server_processes.vector_set_ids. A process
// from a build without that column has a null value, which names the embeddings store's set.
// Such a build can hold the block-index lease but writes no window into embedding_set_rows, so
// a next set can remain incomplete while it serves. Configure a next embedder only after every
// process of that build has left. The embeddings store retains embedder_active coordination;
// a set in embedding_set_rows fixes its identity and every process configured with it fills it.
//
// To complete a switch, give the current embedder the moved set's endpoint, passage deployment,
// query deployment, tokens-per-minute quota, size, text version and floor, and remove the next
// embedder. Registration takes the existing moved set, so the first search reads its stored
// vectors without embedding the corpus again. [Drop] keeps the old set while any live process
// names it, and keeps a newly registered set during [namedGrace]. Its catalog row remains after
// its storage is removed. No set returns to the embeddings table once that store is dropped.
//
// Leaving the next embedder unset is also supported. Changing the current embedder alone can
// register an empty set: meaning search sees only the rows embedded so far, and coverage returns
// SEARCH_COVERAGE_NOT_FILLED until the set is filled. Unsetting size, text version and floor is
// not a vector rollback. [Register] first takes an existing live set for that identity and text
// version; it uses embeddings only while that store remains available. Otherwise it creates a
// new set and fills it in the background.
//
// # Copies of the corpus
//
// packages/envoy/scripts/README.md, "Measuring search on a copy of the corpus", documents the
// evaluation Job, corpus-copy.sh and identity rewriting. A restored set is recounted before
// serving and its indexes are checked in pg_index, not inferred from its stored fill record.
package vectorsets
