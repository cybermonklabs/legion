-- 20261103205042_refs_grammar_seed.up.sql
-- replaces: 20261103205042_refs_grammar_seed.up.sql sha256:b7e0e62840b7d0f659f21f87d7ab0d46d61d03cb93f1d8d19ddfa5b2dff85154
-- Owes an index with the whole grammar to every text already stored: each comment, each ask, each
-- issue message and each document with a markdown version - the sources rebuild-refs read at this
-- release (refs.RebuildAll) - and each such document's scope, since a `#id` any of those texts
-- wrote before its question settled resolves now and was indexed by no build that stored it.
-- Since 20261117002045 created artifact_retirements, rebuild-refs leaves out a retired document.
-- It enqueues every row of those sources rather than the ones whose text looks like a citation:
-- no SQL predicate finds a bare issue key, a `#id` or a short id, which is why the triggers of
-- the four migrations before it never read what a text says either. Their WHEN clauses test only
-- which columns a write changed and whether messages.issue_key, asks.block_artifact_id or
-- artifact_versions.markdown is null. The drain reads each text once and writes only what moved.
-- Those triggers are live by now, so a write that lands while this runs is owed by its trigger,
-- and a row a trigger already wrote keeps its enqueued_at.
-- Reads comments, asks, messages, artifacts and artifact_versions (ACCESS SHARE) and writes only
-- refs_grammar_owed (0126's precedent).
--
-- A write of a text already stored can wait for the seed to commit if its trigger meets a `(kind,
-- id)` key inserted but not yet committed. A writer touching two stored sources in reverse seed
-- order can deadlock with it (`40P01`), which `internal/pgmigrate` does not retry.
--
-- replaces: 20261103205042_refs_grammar_seed.up.sql sha256:b834ac9b97f0a29f75285a8035b5f2ff290370351e917366083ffe59fce4bad2
-- replaces: 20261103205042_refs_grammar_seed.up.sql sha256:24119bdc9d4766d8006e6714b8f06bb4b80cbf9fd560da80e8549923a5b3708b
-- `20261103205037` creates the queue empty at deploy, and the seed inserts
-- new work rather than rewriting a stored row. The server drains it in
-- `docs.Service.RunBlockIndexReconciliation`, in the whole-grammar batch following the documents,
-- block-grammar and item-block batches. Pre-release text gets its links and edges with no edit or
-- command run.
insert into refs_grammar_owed (kind, id)
select 'comment', id from comments
union all
select 'ask', id from asks
union all
select 'message', id from messages where issue_key is not null
union all
select owed.kind, a.id from artifacts a, unnest(array['artifact', 'scope']) as owed(kind)
where exists (select 1 from artifact_versions v where v.artifact_id = a.id and v.markdown is not null)
on conflict (kind, id) do nothing;
