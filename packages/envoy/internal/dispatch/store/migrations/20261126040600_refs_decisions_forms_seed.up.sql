-- replaces: 20261126040600_refs_decisions_forms_seed.up.sql sha256:690929601415733cdb45bf90c90424491847f7276ced71e568c6984a967574f3
-- 20261126040600_refs_decisions_forms_seed.up.sql
-- Owes an index with the reading of an issue's Decisions page (20261126040000) to every text
-- already stored: each comment, each ask, each issue message and each document with a markdown
-- version - the sources rebuild-refs reads (refs.RebuildAll), and the ones 20261117025905 seeded.
-- No build that stored them read that page as this release does, so the issue's edge of
-- `dispatch://CORE-45/decisions` was not written and the retired document's edge was written for
-- `/issues/CORE-45/decisions` in its place.
-- It enqueues every row rather than the ones whose text looks like such a link: no SQL predicate
-- finds them, since a link's address may be written percent-encoded (`/issues/CORE-45/%64ecisions`
-- reads as the same page), and an edge to the retired document is not left by every build that
-- stored the text, which is why the triggers before it enqueue on what a re-index writes rather
-- than on what a text says. The drain reads each text once and writes only what moved.
--
-- It writes refs_decisions_forms_seed_owed, the bootstrap queue, and no other table: the live
-- queue, refs_decisions_forms_owed, is the one the triggers of 20261126040100-20261126040500 write
-- for the release before, and the two share no key. The seed is one statement that inserts a
-- row for every stored text and holds them uncommitted until it commits, so a seed into the live
-- queue made every writer of a stored text wait for it, the writer of the release before when its
-- settle was relayed, and a writer that relayed two sources in the reverse of the seed's order
-- deadlocked with it (40P01), which the migration runner does not retry. Nothing but this
-- statement inserts into the bootstrap queue, so it waits for no writer and no writer waits for
-- it, and the deadlock is not there to have. A write that lands while it runs is owed by the
-- triggers, in the live queue, and a source in both is indexed once: a complete index clears its
-- row of each (refs.queueSettleSourceOwed).
-- It runs after the triggers, so no write is between a seed that has read it and a relay that has
-- not begun, and in a migration of its own: it holds no lock beyond ACCESS SHARE on comments, asks,
-- messages, artifacts and artifact_versions, which it reads, and ROW EXCLUSIVE on the table it
-- writes, so no create trigger above holds the lock of a table the writers of a text write for as
-- long as it runs.
-- The queue holds rows only from this statement, so a drain that finds it empty is finished, and
-- stops reading it (docs.formsDrain).
-- kept for one release: decisions-ref-repair
--
-- Migration `20261126040600_refs_decisions_forms_seed` owes that index to every text already
-- stored: each comment, each ask, each issue message and each document with a markdown version, as
-- `20261117025905` does for `refs_forms_owed`, and for its reason, since no SQL predicate finds
-- the texts (a link's address may be written percent-encoded).
-- It writes `refs_decisions_forms_seed_owed`, the bootstrap queue, and no other table, and nothing
-- else inserts into that table:
-- the live queue is the one the relay and the insert triggers write for the release before, and
-- the two share no key.
-- A seed into the live queue could block a writer on an uncommitted key.
-- If a writer owed two sources in the reverse order of the seed, this could deadlock (`40P01`),
-- which the migration runner does not retry.
-- The bootstrap queue has no such writer, so the seed waits for no write and no write waits for
-- it, and a write that lands while it runs is owed by the triggers in the live queue
-- (`TestAWriteOfTheReleaseBeforeNeverWaitsForTheSeed`).
-- A source can be in both queues, and a complete index of it by this build clears its row of each:
-- the delete of the live row, and of the bootstrap row beside it, is the statement after the
-- delete from `refs_forms_owed`.
-- The seed runs after every trigger above, so no write is between a seed that has read it and a
-- trigger that has not begun, and in a migration of its own, so that no `create trigger` holds the
-- lock of a table the writers of a text write for as long as the seed runs.
-- It takes `ACCESS SHARE` on `comments`, `asks`, `messages`, `artifacts` and `artifact_versions`
-- and `ROW EXCLUSIVE` on the queue it writes.
-- Its census answers `0`: the one table it writes is `20261126040000`'s, which holds no row at
-- deploy, and the rows it inserts are new work owed, not a rewrite.
--
-- The duty that drains `refs_forms_owed` drains both queues too, one pass of each in a tick, the
-- forms queue first, the live queue next and the bootstrap queue last, each with a cursor, a memo
-- of the documents it found live ahead and a log line of its own (`queue=`);
-- the tick waits 2 s when any pass was full and 30 s otherwise, and a pass that fails or is full
-- never keeps another from running.
-- Only the seed migration writes the bootstrap queue, so the first pass that runs without an error
-- and leaves it empty ends its drain, which logs that once and reads the queue no more for the
-- life of the process; a database whose seed found no text costs the duty that one read and count.
-- Its lease is `refs-forms-store`, which no earlier build takes: the paragraph of the store forms
-- queue's relay migration, `20261206140100_refs_forms_store_relay_trigger.up.sql`, says why.
-- The duty reserves the one connection of the lease pool the forms drain holds (`refs forms` in
-- `cmd/dispatch/startup_leases.go`), so the pool is no larger.
-- During a roll a process of the release before still drains `refs_forms_owed` with the grammar it
-- knows, so each row it takes is relayed here and indexed again by this build, which costs work
-- and loses nothing.
-- A row is re-indexed only while it holds the `enqueued_at` it was listed with, under the source's
-- owner lock (`refs.StillOwed`, `docs.Service.indexOwedDocument`), so a write that lands between
-- the listing and the lock leaves the row for the next pass.

insert into refs_decisions_forms_seed_owed (kind, id)
select 'comment', id from comments
union all
select 'ask', id from asks
union all
select 'message', id from messages where issue_key is not null
union all
select 'artifact', a.id from artifacts a
where exists (select 1 from artifact_versions v where v.artifact_id = a.id and v.markdown is not null)
on conflict (kind, id) do nothing;
