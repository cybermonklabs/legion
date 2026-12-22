-- replaces: 20261126040600_refs_decisions_forms_seed.up.sql sha256:690929601415733cdb45bf90c90424491847f7276ced71e568c6984a967574f3
-- 20261126040600_refs_decisions_forms_seed.up.sql
-- Owes an index with the reading of an issue's Decisions page (20261126040000) to every text
-- already stored: each comment, each ask, each issue message and each document with a markdown
-- version - the ones 20261117025905 seeded, and the sources rebuild-refs reads (refs.RebuildAll)
-- but for a retired document, which RebuildAll leaves out and this seed owes too.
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
-- queue, refs_decisions_forms_owed, is the one the triggers of 20261126040100-20261126040500
-- insert into, whichever build's write fires them. No writer inserts into both, though one source
-- can be owed in both. The seed is one statement that inserts a row for every stored text and
-- holds them uncommitted until it commits, so a seed into the live queue would make every writer
-- of a stored text wait for it, the writer of the release before when its settle is relayed, and
-- a writer that relays two sources in the reverse of the seed's order would deadlock with it
-- (40P01), which the migration runner does not retry. Nothing but this statement inserts into the
-- bootstrap queue, so it waits for no writer and no writer waits for it, and the deadlock is not
-- there to have. A write that lands while it runs is owed by the triggers, in the live queue, and
-- a source in both is indexed once: a complete index clears its row of each
-- (refs.queueSettleSourceOwed).
-- It runs after the triggers, so no write is between a seed that has read it and a relay that has
-- not begun, and in a migration of its own: it holds no lock beyond ACCESS SHARE on comments, asks,
-- messages, artifacts and artifact_versions, which it reads, and ROW EXCLUSIVE on the table it
-- writes, so no create trigger above holds the lock of a table the writers of a text write for as
-- long as it runs.
-- The queue holds rows only from this statement, so a drain that finds it empty is finished, and
-- stops reading it (docs.formsDrain).
-- kept for one release: decisions-ref-repair
--
-- TestAWriteOfTheReleaseBeforeNeverWaitsForTheSeed holds this separation.
-- Clearing both queues follows the delete from refs_forms_owed in a separate statement
-- (20261126040100_refs_forms_decisions_relay_trigger.up.sql).
-- The written table is new and the inserts are new work, not a rewrite.
-- replaces: 20261126040600_refs_decisions_forms_seed.up.sql sha256:1f4a0dffa933ed99e6e0aa2da745c1faa6916f0b39ecca821ee44809c02db672
-- replaces: 20261126040600_refs_decisions_forms_seed.up.sql sha256:83ef43a487bf8b64048081dafe895040d3b4971ed6d074701effa4e4ab56f604
-- replaces: 20261126040600_refs_decisions_forms_seed.up.sql sha256:4b610ed8a38528662c69a5d4ac925311b52f1ca4f1def60e27c224dd7d08a6e5
--
-- docs.Service.RunRefsFormsReconciliation and docs.newFormsDrains
-- (internal/dispatch/docs/refs_forms.go) own the queues, their order and the tick's scheduling.
-- The first bootstrap pass that runs without an error and leaves it empty ends its drain,
-- logs that once and reads it no more for the process's life. An empty seed costs one read and count.
-- A later release gave the duty the lease `refs-forms-result` (docs.RefsFormsLease), which no
-- earlier build took: the result forms queue's relay migration,
-- `20261211023100_refs_forms_result_relay_trigger.up.sql`, says why.
-- The duty reserves the one connection of the lease pool the forms drain holds (`refs forms` in
-- `cmd/dispatch/startup_leases.go`), so the pool is no larger.
-- During a roll a process of the release before still drains `refs_forms_owed` with the grammar it
-- knows, so each row it settles for a source that still exists is relayed into the live queue,
-- refs_decisions_forms_owed (20261126040100), and indexed again by this build, which costs work
-- and loses nothing.
-- A row is re-indexed only while it holds the `enqueued_at` it was listed with, under the source's
-- owner lock (`refs.StillOwed`, `docs.Service.indexOwedDocument`). No write moves that time: each
-- trigger inserts with `do nothing`, and nothing but the seed inserts into the bootstrap queue. A
-- write of this release that indexes the source's whole text between the listing and the lock
-- settles the row itself, so StillOwed finds it gone and the drain writes nothing. Any other write
-- there, such as one of the release before, leaves the row as it was, and the drain indexes the
-- text as it stands under the lock. A document whose latest version moves after the drain read it
-- is the exception: indexOwedDocument then writes nothing and leaves the row for the next pass.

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
