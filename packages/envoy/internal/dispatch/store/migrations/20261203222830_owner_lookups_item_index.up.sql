-- 20261203222830_owner_lookups_item_index.up.sql — the owner lookups that read one item's events
-- by its id read them through the item's own index at every cut, and it makes six lookups more:
-- five for the reads at a past time, an ask's events at a cut, the tests that an ask, a comment or
-- a message did not change after a cut, and a keyword version's later version at a cut; and one,
-- dispatch_ask_opened_event_ids, for the read of the asks' opening events at the present (events'
-- openedEventIDsStatement). Each lookup it makes or replaces runs one generic plan of its body for
-- every call in a session.
--
-- The owner lookups of 20261129182417 read one item's events by the item's id in their payload,
-- as their owner, since under row security the payload's ->> is not leakproof and the request role
-- keeps no index for it (form F2: the statement passes only the id of a row it read under row
-- security). Each named the item's id, its types and its test of the cut in one condition. Two
-- other indexes can serve such a read, each reading far more of the log than the item's events:
--
--   - events_created_at holds every event by its time. PostgreSQL keeps no statistics of an
--     expression of the payload, so it takes an item to have hundreds of events, and a comparison
--     of created_at with the cut beside the item's id can read as the cheaper scan through that
--     index, every event on one side of the cut for each item: near the start of the log, where
--     few events are before the cut, a test of the events at the cut, and near its end, where few
--     are after it, a test of the events after it; and a comparison with the time post_body_history
--     began, every event between that time and the cut.
--   - The edit and delete types of a post alone imply the predicate of events_post_text_changes
--     (20261121160853), the index of every post's text changes in event id order. A read that named
--     them beside the order by id and the limit could be planned on that index in id order, testing
--     each event for the post's id and expecting the limit to stop the scan early; for a post with
--     no edit after the cut, that read walks the whole index.
--
-- Each read below of one ask's, comment's or message's events at a cut, but the three unchanged
-- tests (below), names the item's id and its types alone in a subquery of its own, which OFFSET 0
-- keeps from being pulled up, and tests the cut, a type it reads of those types, the order and the
-- limit outside it: the subquery names nothing but what the item's own index serves, keyed by the
-- id, whose predicate the types imply (events_comment_state, events_message_state,
-- events_ask_state, events_ask_follower). A read of a post's edits names its state types in the
-- subquery and tests the edit and delete types outside. Where the index's predicate also holds
-- created_at is not null (events_ask_state), the subquery tests created_at > '-infinity', which
-- every event passes: only a comparison of created_at proves that predicate to the planner, and a
-- range of the whole log is no cheaper read through events_created_at than the item's own index. A
-- read of an ask's state of one type names every state type, and tests the type outside, so that
-- it takes that index: a list of ask.opened alone implies the predicate of events_ask_payload_id
-- too. The item's own index holds created_at, and a scan of it reads each event's row for its type
-- or its payload anyway, so the tests outside the subquery read the rows a test inside it would.
-- An order and a limit outside it do not stop that scan early: PostgreSQL pushes neither into a
-- subquery it cannot flatten, so a read of the newest event at the cut or the first after it
-- fetches each of the item's state events, a few for each item, and sorts them.
--
-- Each function below sets plan_cache_mode = force_generic_plan beside its search_path, so its
-- body is planned once in a session, at its first call, for no argument's value, and that plan
-- serves every later call. Under the default setting PostgreSQL plans a SQL function's body as it
-- plans a prepared statement: for the call's argument values at each of the first five calls in a
-- session, and at each later call for as long as those plans cost less than the generic one. A
-- statement that calls a lookup for each row it reads then plans the body again for each row, for
-- the first five rows of a session at the least, and each of those plans reads buffers of its own:
-- the metapage of each btree index of events that has no root page yet, since PostgreSQL keeps an
-- index's height only once it has one, and, for a cut past the newest value of the statistics of
-- created_at, the newest entries of events_created_at, read for the true end of the range. A
-- search at a cut calls the lookups for each issue, document and post it reads, where a search at
-- the present reads the same rows in one statement planned once. For the same reason it replaces,
-- with their bodies unchanged, the three lookups of 20261129182417 that a keyword search at a cut
-- calls for each row it reads: dispatch_issue_state_at and dispatch_issue_changed_at (the issues
-- shadow) and dispatch_artifact_renamed_after (the artifacts shadow). Each read below takes its
-- index in its generic plan, the one plan it runs, which EXPLAIN (GENERIC_PLAN) of its body reads
-- with no argument bound; an EXPLAIN of the body with its arguments bound reads the plan made for
-- those values, which the function never runs.
--
-- The six new functions are form F2 too, each given the id of a row its statement read under row
-- security, or the ids of such rows, and answering only what those rows' own events, or their own
-- item's versions, say of them:
--
--   dispatch_ask_events_at        the ask's state events at the cut, every column a read of them
--                                 takes (asof.AskEventsAtCut): an ask's edits and answers at a cut
--                                 (api's askEventsSource), the asks' opening events (events'
--                                 openedEventIDsQuery), a copied ask's history (docs'
--                                 copiedAskHistoryStatement) and a session's answers at a cut
--                                 (sessionanswers' cutAnswerEvents).
--   dispatch_ask_unchanged_after  whether every state event of the ask began at or before the cut,
--                                 null for an ask with none (asof.AskUnchangedAfter).
--   dispatch_comment_unchanged_after  whether every state event of the comment began at or before
--                                 the cut and one of them creates it, null for a comment with none
--                                 (asof.CommentUnchangedAfter).
--   dispatch_message_unchanged_after  whether every state event of the message began at or before
--                                 the cut, null for a message with none (asof.MessageUnchangedAfter).
--   dispatch_text_version_later_at  the event_seq of a later version of the keyword version's item
--                                 that began at or before the cut, none where no such version did
--                                 (store.TextVersions.Holds).
--   dispatch_ask_opened_event_ids  the lowest id of each ask's events of the types that
--                                 events_ask_payload_id holds, the ask's opening event, given the
--                                 ids of the asks the statement read (events.OpenedEventIDs at the
--                                 present).
--
-- The meaning search at a cut reads the three unchanged tests for each window its walk tests,
-- keyed by the window's item's present row, which the request role reads under row security. Each
-- reads the item's state events in one probe of its own index and tests their times with bool_and,
-- never as max(created_at) against the cut: PostgreSQL answers a max alone from
-- events_created_at, read from the newest event of the whole log down until one of the item's.
--
-- A keyword search at a cut reads dispatch_text_version_later_at for each version of the keyword
-- table that the query's words match (api's searchAsOfVersions), keyed by that version's row,
-- which the request role reads under row security. The table's policy reads project_key, which
-- search_text_versions_item_start does not hold, so the request role reads a later version's test
-- through the primary key and each later version's row; the function reads that index alone, by
-- the item's kind, id and the cut in a subquery of its own, and tests event_seq, which the index
-- includes, outside it. The search reads one bit of it, whether a later version exists, and that
-- bit may come from a version of a project the viewer does not see: it only drops the older
-- version from the search, as it does for a viewer who sees every project, and reads nothing of
-- the later version.
--
-- Each read of an ask at the present reads the asks' opening events (events' OpenedEventIDs,
-- through api's attachOpenedEventIDs and queueAskDetails, the Inbox and the issue read among them)
-- by the asks' ids in their payload, which events_ask_payload_id (0030) keys. Under row security
-- the request role keeps no index condition for that ->>, with every project public too, and walks
-- the whole index, testing each event's payload after the policy. So the read reads the asks
-- under row security and passes their ids to dispatch_ask_opened_event_ids, which reads that
-- index alone, keyed by the ids, under the index's own type list: never events_ask_state, which
-- only a read at a cut takes (20261120004316). An ask's events are the ask's own, so the function
-- applies no rule of its own.
--
-- It replaces dispatch_text_version_matches (20261129015910) too, with its body unchanged. A search
-- at a cut passes it the query's words alone (api's searchAsOfWordsMatched), lexemes, & and |,
-- which the table's GIN index answers with no read of a vector, and its generic plan reads that
-- index by the words. A plan made for the words' value can take the table's statistics of each
-- word, and where the words are common in the table, read it whole and test each version's vector,
-- every one stored out of line, in place of the index.
--
-- Each is stable, so it reads its caller's snapshot, and parallel safe. Each calls no rule but
-- dispatch_text_version_matches, which applies the policy of search_text_versions itself, as
-- 20261129015910's does, through dispatch_caller_reads_every_row, dispatch_viewer_sees and
-- dispatch_sees_project, each parallel safe. Each pins search_path to pg_catalog, public and names
-- every table by its schema, as 20261129182417's do, and sets plan_cache_mode beside it (above).
-- store.TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds how each runs, and
-- asof.TestTheShadowsUseTheirIndexes, asof.TestAReadOfOneItemsEventsGoesThroughItsOwnIndex,
-- api.TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole and
-- api.TestAskEventQueriesAvoidSequentialEventsScan hold each to its index, each body explained as
-- its generic plan.
--
-- CREATE FUNCTION and CREATE OR REPLACE FUNCTION write only pg_proc and take no table lock, so the
-- census admits the migration at any table size. It neither reads, rewrites nor refuses any row,
-- and the census answers 0. Each replaced function keeps its signature, its return type and its
-- answers. Rollback is an image rollback: the release before this one calls none of the new
-- functions, and the replaced ones answer as before.
--
-- It names no role, so it comes before 20261208180235_dispatch_app_role.

-- The asks shadows (asof/shadows_asks.go): the ask's state events by its id (events_ask_state).

create or replace function public.dispatch_ask_state_at(ask text, cut timestamptz)
returns table (id bigint, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select r.id, r.payload from (
		select e.id, e.created_at, e.payload from public.events e
		where e.payload->>'id' = $1
			and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
			and e.created_at > '-infinity'
		offset 0) r
	where r.created_at <= $2
	order by r.id desc limit 1
$$;

create or replace function public.dispatch_ask_state_after(ask text, cut timestamptz)
returns table (type text, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select r.type, r.payload from (
		select e.id, e.type, e.created_at, e.payload from public.events e
		where e.payload->>'id' = $1
			and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
			and e.created_at > '-infinity'
		offset 0) r
	where r.created_at > $2
	order by r.id limit 1
$$;

create or replace function public.dispatch_ask_handed_back_at(ask text, cut timestamptz)
returns table (id bigint)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select r.id from (
		select e.id, e.type, e.created_at from public.events e
		where e.payload->>'id' = $1
			and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
			and e.created_at > '-infinity'
		offset 0) r
	where r.type = 'ask.handed_back' and r.created_at <= $2
	order by r.id desc limit 1
$$;

create or replace function public.dispatch_ask_opened_by_session_at(ask text, cut timestamptz)
returns table (session_id text, id bigint, created_at timestamptz)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select r.payload->'author'->>'id', r.id, r.created_at from (
		select e.id, e.type, e.created_at, e.payload from public.events e
		where e.payload->>'id' = $1
			and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
			and e.created_at > '-infinity'
		offset 0) r
	where r.type = 'ask.opened' and r.created_at <= $2
		and r.payload->'author'->>'kind' = 'session'
$$;

-- The ask's follows and unfollows by the ask's id as ask_id (events_ask_follower).
create or replace function public.dispatch_ask_follows_at(ask text, cut timestamptz)
returns table (session_id text, follows boolean, id bigint, created_at timestamptz)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select r.payload->>'session_id', r.type = 'ask.follower_added', r.id, r.created_at from (
		select e.id, e.type, e.created_at, e.payload from public.events e
		where e.payload->>'ask_id' = $1 and e.type in ('ask.follower_added', 'ask.follower_removed')
		offset 0) r
	where r.created_at <= $2
$$;

-- The ask's state events at the cut, each with its id, type, created_at, payload and actor
-- (asof.AskEventsAtCut).
create function public.dispatch_ask_events_at(ask text, cut timestamptz)
returns table (id bigint, type text, created_at timestamptz, payload jsonb, actor jsonb)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select r.id, r.type, r.created_at, r.payload, r.actor from (
		select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
		where e.payload->>'id' = $1
			and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
			and e.created_at > '-infinity'
		offset 0) r
	where r.created_at <= $2
$$;

-- Whether every state event of the ask began at or before the cut (asof.AskUnchangedAfter).
create function public.dispatch_ask_unchanged_after(ask text, cut timestamptz)
returns table (unchanged boolean)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select bool_and(e.created_at <= $2) from public.events e
	where e.payload->>'id' = $1
		and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
		and e.created_at > '-infinity'
$$;

-- The shadows of comments and messages (asof/shadows_posts.go): the post's state events by its id
-- (events_comment_state, events_message_state).

create or replace function public.dispatch_comment_created_at(comment text, cut timestamptz)
returns table (id bigint, created_at timestamptz, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select r.id, r.created_at, r.payload from (
		select e.id, e.created_at, e.payload from public.events e
		where e.payload->>'id' = $1 and e.type in ('comment.created', 'comment.answered')
		offset 0) r
	where r.created_at <= $2
	order by r.id limit 1
$$;

create or replace function public.dispatch_comment_state_at(comment text, cut timestamptz)
returns table (id bigint, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select r.id, r.payload from (
		select e.id, e.created_at, e.payload from public.events e
		where e.payload->>'id' = $1
			and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved',
				'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
		offset 0) r
	where r.created_at <= $2
	order by r.id desc limit 1
$$;

create or replace function public.dispatch_comment_state_after(comment text, cut timestamptz)
returns table (type text, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select r.type, r.payload from (
		select e.id, e.type, e.created_at, e.payload from public.events e
		where e.payload->>'id' = $1
			and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved',
				'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
		offset 0) r
	where r.created_at > $2
	order by r.id limit 1
$$;

create or replace function public.dispatch_comment_rewrite_after(comment text, cut timestamptz)
returns table (id bigint, created_at timestamptz)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select r.id, r.created_at from (
		select e.id, e.type, e.created_at from public.events e
		where e.payload->>'id' = $1
			and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved',
				'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
		offset 0) r
	where r.type in ('comment.edited', 'comment.deleted') and r.created_at > $2
	order by r.id limit 1
$$;

create or replace function public.dispatch_comment_rewrites_at(comment text, cut timestamptz, since timestamptz)
returns table (rewrites bigint)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select count(*) from (
		select e.type, e.created_at from public.events e
		where e.payload->>'id' = $1
			and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved',
				'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
		offset 0) r
	where r.type in ('comment.edited', 'comment.deleted') and r.created_at >= $3 and r.created_at <= $2
$$;

-- Whether every state event of the comment began at or before the cut, and one of them creates it
-- (asof.CommentUnchangedAfter).
create function public.dispatch_comment_unchanged_after(comment text, cut timestamptz)
returns table (unchanged boolean)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select bool_and(e.created_at <= $2) and bool_or(e.type in ('comment.created', 'comment.answered'))
	from public.events e
	where e.payload->>'id' = $1
		and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved',
			'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
$$;

create or replace function public.dispatch_message_state_at(message text, cut timestamptz)
returns table (id bigint, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select r.id, r.payload from (
		select e.id, e.created_at, e.payload from public.events e
		where e.payload->>'id' = $1
			and e.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
		offset 0) r
	where r.created_at <= $2
	order by r.id desc limit 1
$$;

create or replace function public.dispatch_message_rewrite_after(message text, cut timestamptz)
returns table (id bigint, created_at timestamptz)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select r.id, r.created_at from (
		select e.id, e.type, e.created_at from public.events e
		where e.payload->>'id' = $1
			and e.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
		offset 0) r
	where r.type in ('message.edited', 'message.deleted') and r.created_at > $2
	order by r.id limit 1
$$;

create or replace function public.dispatch_message_rewrites_at(message text, cut timestamptz, since timestamptz)
returns table (rewrites bigint)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select count(*) from (
		select e.type, e.created_at from public.events e
		where e.payload->>'id' = $1
			and e.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
		offset 0) r
	where r.type in ('message.edited', 'message.deleted') and r.created_at >= $3 and r.created_at <= $2
$$;

-- Whether every state event of the message began at or before the cut
-- (asof.MessageUnchangedAfter).
create function public.dispatch_message_unchanged_after(message text, cut timestamptz)
returns table (unchanged boolean)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select bool_and(e.created_at <= $2) from public.events e
	where e.payload->>'id' = $1
		and e.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
$$;

-- The issues shadow (asof/shadows_issues.go), each body as 20261129182417 has it.

-- The newest whole-issue event of the issue at the cut, by seq (events_issue_state).
create or replace function public.dispatch_issue_state_at(issue text, cut timestamptz)
returns table (seq integer, created_at timestamptz, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select e.seq, e.created_at, e.payload from public.events e
	where e.issue_key = $1 and e.type in ('issue.created', 'issue.updated', 'issue.closed')
		and e.seq = (
			select sx.seq from public.events sx
			where sx.issue_key = $1 and sx.type in ('issue.created', 'issue.updated', 'issue.closed')
				and sx.created_at <= $2
			order by sx.seq desc limit 1)
	limit 1
$$;

-- The latest created_at of the issue's events at the cut: the greater of its events that are not
-- whole-issue events (events_issue_activity) and its whole-issue events (events_issue_state).
create or replace function public.dispatch_issue_changed_at(issue text, cut timestamptz)
returns table (changed_at timestamptz)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select greatest(
		(select max(e.created_at) from public.events e
			where e.issue_key = $1 and e.type not in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= $2),
		(select max(e.created_at) from public.events e
			where e.issue_key = $1 and e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= $2))
$$;

-- The artifacts shadow (asof/shadows_documents.go), the body as 20261129182417 has it: the name
-- the document's first artifact.renamed after the cut replaced (events_artifact_renamed).
create or replace function public.dispatch_artifact_renamed_after(artifact text, cut timestamptz)
returns table (previous_name text)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select r.payload->>'previous_name' from public.events r
	where r.type = 'artifact.renamed' and r.payload->'artifact'->>'id' = $1 and r.created_at > $2
	order by r.id limit 1
$$;

-- The versions of the keyword table that the words match, begun by the cut (api's
-- searchAsOfWordsMatched), the body as 20261129015910 has it.
create or replace function public.dispatch_text_version_matches(query tsquery, cut timestamptz) returns table (kind text, id text, event_seq integer)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select v.kind, v.id, v.event_seq from public.search_text_versions v
	where v.search @@ $1 and v.started_at <= $2
		and ((select public.dispatch_caller_reads_every_row())
			or v.project_key = any((select public.dispatch_viewer_sees())::text[])
			or public.dispatch_sees_project(v.project_key))
$$;

-- A later version of the keyword version's item, in its owner's seq order, that began at or before
-- the cut (search_text_versions_item_start; store.TextVersions.Holds).
create function public.dispatch_text_version_later_at(kind text, id text, seq integer, cut timestamptz)
returns table (event_seq integer)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select r.event_seq from (
		select l.event_seq from public.search_text_versions l
		where l.kind = $1 and l.id = $2 and l.started_at <= $4
		offset 0) r
	where r.event_seq > $3
	limit 1
$$;

-- The asks' opening events at the present: the lowest id of each ask's events of the types that
-- events_ask_payload_id holds, by the ask's id (events_ask_payload_id; events.OpenedEventIDs).
create function public.dispatch_ask_opened_event_ids(asks text[])
returns table (ask text, id bigint)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
set plan_cache_mode = force_generic_plan
as $$
	select e.payload->>'id', min(e.id) from public.events e
	where e.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited') and e.payload->>'id' = any($1)
	group by e.payload->>'id'
$$;
