-- 20261206113010_owner_lookups_issue_candidates.up.sql — the owner-run candidate reads of an
-- issue's children and of the issues it blocks at a cut (form F3 of plan D6, INFRA-6168), for the
-- indexes main adds for them, events_issue_parent and events_issue_blocked_by (20261205233000,
-- 20261205233001).
--
-- An issue read at a cut takes its candidates first: the issues whose whole-issue events at or
-- before the cut name the issue as their parent or in their blocked_by (asof.IssuesNamingParent,
-- asof.IssuesNamingBlocker), and then builds the state of those issues alone. The test of the
-- payload calls jsonb_object_field_text (->>) or jsonb_object_field (->), neither leakproof, so
-- under row security the request role reads no index for it, and the events policy runs its rule
-- for each event the read meets. The events the read keys by are other issues' events, which no
-- row the viewer reads gives, so each function reads its index by the key and the cut as the
-- owner, applies events' own policy to each row, in the policy's order (the fast path by
-- dispatch_caller_reads_every_row, then dispatch_event_row_visible), and answers the keys of the
-- issues whose events it passes alone, as the F3 functions of 20261129182417_owner_lookups do. The
-- statement reads each issue it answers by its key under row security (the issues and issue_links
-- shadows), so an issue the viewer does not read stays out of the answer.
--
-- Each names, in its condition, the type list of the partial index it reads, word for word, so the
-- planner proves the index's predicate (asof's TestEachEventIndexNamesTheTypesItsShadowReads
-- holds the lists to asof's). The blocked-by read tests the payload by containment alone, as
-- asof.IssuesNamingBlocker says why, and drops the events after the cut by created_at, which a GIN
-- index does not order.
--
-- So the blocked-by read is three selects, and the two inner ones end in offset 0, so that no test
-- of a select is pushed into the one below it. The innermost reads events_issue_blocked_by by the
-- containment test alone; the one over it drops the events after the cut; the outer one tests
-- events' policy on what the cut kept. Written as one select, a plan can take created_at <= $2 to
-- events_created_at beside the GIN index (a BitmapAnd), which reads every event at or before the
-- cut, whatever it names: api's TestTheIssueReadAtACutReadsBlocksInProportionToItsCandidates
-- (ao-bounded) measured that read grow by 107 blocks for 30 events that name the target only after
-- the cut, past its bound of 70, where the statement's own read of the events shadow, the cut a
-- literal, grew by 5. And in one filter the planner may test events' policy first, since
-- dispatch_event_row_visible is declared cheaper than the test of created_at, and a viewer off the
-- fast path would then read the rule's rows for each event the cut drops.
--
-- Each is stable, so it reads its caller's snapshot, and pins search_path to pg_catalog, public,
-- naming every table by its schema. Each calls a rule, so neither is parallel safe.
-- store.TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds how each runs, and
-- asof.TestTheShadowsUseTheirIndexes and api.TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole
-- hold each to its index.
--
-- This makes functions. It neither reads, rewrites nor refuses any row, and the census answers 0.
-- The release before this one names none of them, and rollback is an image rollback alone.

-- The issues whose whole-issue events at or before the cut name parent as their parent, once for
-- each such event that events' policy passes (events_issue_parent).
create function public.dispatch_issues_naming_parent(parent text, cut timestamptz)
returns table (issue_key text)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select e.issue_key from public.events e
	where e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.payload->>'parent' = $1 and e.created_at <= $2
		and ((select public.dispatch_caller_reads_every_row())
			or public.dispatch_event_row_visible(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload))
$$;

-- The issues whose whole-issue events at or before the cut name target in their blocked_by, once
-- for each such event that events' policy passes (events_issue_blocked_by).
create function public.dispatch_issues_naming_blocker(target text, cut timestamptz)
returns table (issue_key text)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select kept.issue_key from (
		select found.issue_key, found.project_key, found.artifact_id, found.type, found.payload from (
			select e.issue_key, e.created_at, e.project_key, e.artifact_id, e.type, e.payload from public.events e
			where e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.payload->'blocked_by' @> jsonb_build_array($1::text)
			offset 0) found
		where found.created_at <= $2
		offset 0) kept
	where (select public.dispatch_caller_reads_every_row())
		or public.dispatch_event_row_visible(kept.project_key, kept.issue_key, kept.artifact_id, kept.type, kept.payload)
$$;
