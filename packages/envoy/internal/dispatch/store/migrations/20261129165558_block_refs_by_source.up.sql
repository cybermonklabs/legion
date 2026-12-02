-- 20261129165558_block_refs_by_source.up.sql — heldByABlock's probe of block_refs keeps
-- block_refs_to_source under row security (plan D6, group C, form F2; departure 19, INFRA-6168).
--
-- heldByABlock (refs/graph.go) hides a document's own mention of a target behind the edge of a
-- block of that document that links to the same target: it asks block_refs whether a row of the
-- target's to_kind and to_id names the document. block_refs_to_source keys those three, the
-- document as text, `(artifact_id)::text`, so one probe reads the document's links to the target
-- and no other (INFRA-4704's c-graph-edges, refs TestEdgesIntoANodesBlocksAnswerWhatMainsStatementDid).
-- The cast calls uuid_out, which is not leakproof, so under row security PostgreSQL uses no index
-- for it: the request role keyed only to_kind and to_id and tested the document in a filter after
-- the policy, a read of every block link to the target for each document that mentions it. The
-- typed column compared with the document's uuid is served by no index that leads with the
-- target, and block_refs keeps one index of targets (README, "Database migrations"), so the probe
-- takes form F2.
--
-- dispatch_block_refs_by_source is that lookup: the block links of the document source to the
-- target target_kind, target_id, read as its owner through block_refs_to_source, each as the five
-- columns of its primary key. Its caller passes only the from_id of a mention edge it read under
-- row security, whose refs row names the document, and the target that edge names, so the function
-- applies no rule of its own; the caller reads each row it answers by block_refs' primary key under
-- row security, so a link the policy of block_refs hides is no row of the probe. It answers the
-- whole key, the target too, so the caller's read of block_refs is keyed on the lookup's row alone
-- and can be no read of the table by the target the caller's own row names, which would read every
-- link to the target once for each probe.
--
-- It is stable, so it reads its caller's snapshot, and pins search_path to pg_catalog, public,
-- naming its table by its schema, so a caller's search_path cannot hand it another table. It calls
-- no rule, so it is parallel safe. It is declared at rows 1: a document links a target from one
-- block, or from a few, and the planner reads no estimate through a function, whose default of
-- 1000 rows would cost the probe above it as a read of a thousand links.
-- store.TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds how it runs, and
-- api.TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole holds it to its index.

create function public.dispatch_block_refs_by_source(target_kind text, target_id text, source text)
returns table (artifact_id uuid, block_id text, to_kind text, to_id text, kind text)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select b.artifact_id, b.block_id, b.to_kind, b.to_id, b.kind from public.block_refs b
	where b.to_kind = $1 and b.to_id = $2 and b.artifact_id::text = $3
$$;
