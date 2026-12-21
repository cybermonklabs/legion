-- 20261221013737_refs_one_source_owed.up.sql
-- The queues of text owed an index by the rule that gives each mention one source (INFRA-7366's
-- R2). This release indexes a mention written inside an ask block once, under the document: an
-- ask a document block holds indexes only its answer (refs.AskIndexedText), and a document reads
-- no reference in the `selected` or `answer` value of an old ask opener (refs.DocumentIndexed).
-- It indexes no key and no `#id` written bare in code (text.Indexed). The release before indexes
-- both, so its index of a text writes an edge this release would not write, and a re-index by this
-- release deletes it.
--
-- Two queues, with the same columns and the same ordered index, the order the drain reads in:
--   - refs_one_source_owed, the live queue, which only 20261221013738's relay writes;
--   - refs_one_source_seed_owed, the bootstrap queue, which only 20261221013739's seed writes,
--     for the text stored before this release.
-- They are two tables so that no key is written by both, as 20261126040000's two are: the seed
-- inserts its rows in one transaction, and a writer of the release before whose settle the relay
-- copies into the live queue would wait for every key the seed has inserted and not committed.
--
-- A queue of its own rather than a row of refs_forms_owed or of a queue a delete from it relays
-- into: the release before drains refs_forms_owed, refs_decisions_forms_owed,
-- refs_store_forms_owed and refs_result_forms_owed, and settles a source's row of each as soon as
-- it has indexed the text by its own rule, so a write it makes during the roll leaves no row there
-- for this release to find. It knows nothing of these tables, so the row the relay writes stays
-- until this release indexes the text itself. This release clears the row after its delete from
-- refs_forms_owed, in the statement that clears the other relayed queues
-- (refs.settleRelayedFormsStatement).
--
-- No `scope` kind, as refs_forms_owed has none: the rule changes no `#id` of a question block.
--
-- This migration creates only the tables and their indexes and takes no existing table's lock;
-- the next takes refs_forms_owed's trigger lock in a transaction of its own.
-- kept for one release: one-source-ref-repair
create table refs_one_source_owed (
  kind text not null check (kind in ('comment', 'ask', 'message', 'artifact')),
  id uuid not null,
  enqueued_at timestamptz not null default now(),
  primary key (kind, id)
);
-- kept for one release: one-source-ref-repair
create table refs_one_source_seed_owed (
  kind text not null check (kind in ('comment', 'ask', 'message', 'artifact')),
  id uuid not null,
  enqueued_at timestamptz not null default now(),
  primary key (kind, id)
);
-- The indexes the drain reads through, on the whole order it reads in (refs.ListOwedAfter, `order
-- by enqueued_at, kind, id limit $1`): the seed gives each of its rows one enqueued_at, so an index
-- on that column alone would leave each pass sorting the whole backlog before its limit could cut
-- it (refs_forms_owed_enqueued's reason).
create index refs_one_source_owed_enqueued on refs_one_source_owed (enqueued_at, kind, id);
create index refs_one_source_seed_owed_enqueued on refs_one_source_seed_owed (enqueued_at, kind, id);
