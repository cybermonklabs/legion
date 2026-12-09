-- 20261129015910_search_candidates.up.sql — the owner-run candidate functions of the reads whose index row security takes away (form F3 of plan D6, INFRA-6168), and the one owner lookup by visible keys (form F2) the session answers read takes beside them.
--
-- Under row security PostgreSQL uses no index for a condition that calls a function that is not
-- leakproof on a table with a policy: ts_match_vq (@@), jsonb_exists_any (?|), arraycontains (@>)
-- and the ->> of a partial index's predicate are none of them leakproof, so a request read of a
-- GIN index (issues_search, comments_search, asks_search, messages_search, document_search_vector,
-- search_text_versions_search, asks_open_approval_documents, events_person_words_destinations)
-- reads its whole table under dispatch_app. Each F3 function below is that read's candidate step: it
-- runs as its owner (security definer), which row security does not meet, so it reads the index,
-- and it applies the viewer rule of its table's policy itself, in the policy's order: the R5 fast
-- path (dispatch_viewer_open and not dispatch_viewer_private) first, then the policy's predicate,
-- which is the rule function that policy calls (20261128165628_row_security_functions), never a
-- second spelling of it: issues' and search_text_versions' the viewer's own list and
-- dispatch_sees_project over the row's project, comments' and asks'
-- dispatch_issue_or_document_visible, messages' dispatch_message_row_visible, artifacts'
-- dispatch_artifact_row_visible (which document_search's dispatch_artifact_visible answers for the
-- document the function has joined already) and events' dispatch_event_row_visible. It answers
-- the keys of the rows it found and nothing else. The statement that calls it reads each row by
-- that key under row security, so a row it answers passes both, and its rank, its filters and its
-- columns are read from the row the policy let through. The rule in the candidate step is the
-- policy's own, so a limit or a page the statement takes over the keys counts no row the viewer
-- cannot read and loses none it can; the read under row security is what hides.
--
-- Each F3 function answers every row it matches where its caller is not the request role, as every
-- policy passes any role but dispatch_app (dispatch_request_role), or where the viewer is open
-- while no project is private (the R5 fast path): dispatch_caller_reads_every_row, the first two
-- arms of every policy as an owner-run function applies them itself. A definer runs as its owner,
-- whose current_user is not dispatch_app, so that function reads the role its caller runs as from
-- the role setting (current_setting('role')), which set role, the request pool's settings
-- statement and store.AsOwner write and a definer leaves as it is. The system pool, the release
-- before this one and the read login set no role and read every match, as on main. It is SQL,
-- stable, neither security definer nor SET, so the function that calls it inlines it, and each
-- asks it as (select public.dispatch_caller_reads_every_row()), one init plan per statement.
--
--   dispatch_issue_matches        the issues whose search matches a tsquery, of one project or ('')
--                                 of every project (issues_search).
--   dispatch_comment_matches      the comments so, by the project of their issue or document
--                                 (comments_search).
--   dispatch_ask_matches          the asks so, by the project of their issue or document, the
--                                 document their typed block is in where they have none
--                                 (asks_search).
--   dispatch_issue_message_matches the messages on an issue so (messages_search); a message on no
--                                 issue is no keyword arm's row.
--   dispatch_document_matches     the documents whose latest version matches so, by their project
--                                 (document_search_vector).
--   dispatch_text_version_matches the versions of the keyword table that match a tsquery and began
--                                 at or before a cut (search_text_versions_search); the statement
--                                 keeps the one of each item that held at the cut.
--   dispatch_open_approval_asks   the open approval requests naming any of a list of documents
--                                 (asks_open_approval_documents).
--   dispatch_person_words_to      the events a person wrote of the five types that carry a
--                                 person's words to a session, created since a time, that the
--                                 outbox published to a topic (events_person_words_destinations).
--                                 Its types are model.PersonWordsEventTypesSQL and the index's
--                                 predicate, written out so the predicate is proved.
--   dispatch_person_words_to_at_cut the same events created by a cut too: the read at a past
--                                 time, whose events shadow bounds the statement's own read of
--                                 events by the cut, gives the index read that bound as well, so
--                                 it reads no event the topic received after the cut. It is a
--                                 function of its own, not a bound the present read passes as
--                                 null: in the generic plan of a body that takes both bounds as
--                                 parameters the planner costs the window at half a percent of a
--                                 person's events, and reads them through
--                                 events_person_words_with_declines (measured in the session
--                                 answers' plan test).
--
-- dispatch_ask_answered_events is form F2: the ask.answered events of a list of asks, by the
-- ask's id in their payload (events_ask_payload_id, whose key ->> is not leakproof). Its caller,
-- the session answers read, passes only the ids its own events name, events that
-- dispatch_person_words_to or dispatch_person_words_to_at_cut answered and the statement read by
-- key under row security, so an id it passes is one of an ask the viewer's events already name,
-- and the function applies no rule of its own; the statement reads each event it answers by key
-- under row security, so an event events' policy hides is no row of it.
--
-- Its body names the asks' ids and the four types of events_ask_payload_id's own predicate in a
-- subquery of its own, which offset 0 keeps from being pulled up, and tests ask.answered outside
-- it, as the lookups of 20261203222830 do. The one type ask.answered also proves the predicate of
-- events_issue_ask_turns (20261204124953), a partial index of every ask.opened, ask.handed_back,
-- ask.answered and ask.resolved event by issue, which keys nothing the body reads. In the generic
-- plan the planner cannot count the ids, takes them to match a few rows, and with that type
-- beside the ids adds a read of that whole index to narrow them (a BitmapAnd): a read with no
-- index condition of every ask-turn event of the log at each call
-- (sessionanswers.TestTheAnswersReadReadsOnlyTheSessionsWindowThroughItsIndex). The four types
-- prove the predicate of events_ask_payload_id and of no other index of events:
-- events_issue_ask_turns holds no ask.edited event, and events_ask_state holds only events whose
-- created_at is not null, which no condition of the body says. So no plan of the body can read
-- either of them. The subquery also reads the opening, resolution and edit events of each ask it
-- is given, a few rows for each ask, and the test of the type outside it drops them.
--
-- Each is stable, so it reads its caller's snapshot, and pins search_path to pg_catalog, public,
-- naming every table by its schema, so a caller's search_path cannot hand it another table. A
-- function is parallel safe where every rule it calls is (dispatch_sees_project), and left
-- parallel unsafe, as those rules are, where it calls one that is not. Each is declared at rows
-- 10. The planner reads no estimate through a function, and a set-returning function's default
-- is 1000 rows, which costs the statement over it for a thousand matches where the index read it
-- replaces was costed for the few a word matches: on a fixture of two thousand rows a table, the
-- search statement then hashed every document block once (askBlockNodeSQL's exists) rather than
-- probe document_blocks_pkey for each ask it matched, and each arm read its rows by key for
-- fewer matches than that. At 10 the statement over a function is costed as it was over the
-- index, and a match read by key is read through that key.
-- store.TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds how each runs, and
-- api.TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole holds each to its index.
--
-- This makes functions. It neither reads, rewrites nor refuses any row, and the census answers 0.
-- The release before this one names none of them, and rollback is an image rollback alone.

create function public.dispatch_caller_reads_every_row() returns boolean
language sql stable parallel safe
as $$
	select current_setting('role', true) is distinct from 'dispatch_app'
		or (public.dispatch_viewer_open() and not public.dispatch_viewer_private())
$$;

create function public.dispatch_issue_matches(query tsquery, project text) returns table (key text)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
as $$
	select i.key from public.issues i
	where i.search @@ $1 and ($2 = '' or i.project_key = $2)
		and ((select public.dispatch_caller_reads_every_row())
			or i.project_key = any((select public.dispatch_viewer_sees())::text[])
			or public.dispatch_sees_project(i.project_key))
$$;

create function public.dispatch_comment_matches(query tsquery, project text) returns table (id uuid)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select c.id from public.comments c
	left join public.issues i on i.key = c.issue_key
	left join public.artifacts a on a.id = c.artifact_id
	where c.search @@ $1 and ($2 = '' or coalesce(i.project_key, a.project_key) = $2)
		and ((select public.dispatch_caller_reads_every_row())
			or public.dispatch_issue_or_document_visible(c.issue_key, c.artifact_id))
$$;

create function public.dispatch_ask_matches(query tsquery, project text) returns table (id uuid)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select k.id from public.asks k
	left join public.issues i on i.key = k.issue_key
	left join public.artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
	where k.search @@ $1 and ($2 = '' or coalesce(i.project_key, a.project_key) = $2)
		and ((select public.dispatch_caller_reads_every_row())
			or public.dispatch_issue_or_document_visible(k.issue_key, k.artifact_id))
$$;

create function public.dispatch_issue_message_matches(query tsquery, project text) returns table (id uuid)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select m.id from public.messages m
	join public.issues i on i.key = m.issue_key
	where m.search @@ $1 and ($2 = '' or i.project_key = $2)
		and ((select public.dispatch_caller_reads_every_row())
			or public.dispatch_message_row_visible(m.id, m.issue_key, m.author, m.target, m.in_reply_to))
$$;

create function public.dispatch_document_matches(query tsquery, project text) returns table (artifact_id uuid)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select v.artifact_id from public.document_search v
	join public.artifacts a on a.id = v.artifact_id
	where v.search @@ $1 and ($2 = '' or a.project_key = $2)
		and ((select public.dispatch_caller_reads_every_row())
			or public.dispatch_artifact_row_visible(a.issue_key, a.project_key, a.session_id))
$$;

create function public.dispatch_text_version_matches(query tsquery, cut timestamptz) returns table (kind text, id text, event_seq integer)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
as $$
	select v.kind, v.id, v.event_seq from public.search_text_versions v
	where v.search @@ $1 and v.started_at <= $2
		and ((select public.dispatch_caller_reads_every_row())
			or v.project_key = any((select public.dispatch_viewer_sees())::text[])
			or public.dispatch_sees_project(v.project_key))
$$;

create function public.dispatch_open_approval_asks(documents text[]) returns table (id uuid)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select k.id from public.asks k
	where k.kind = 'approval' and k.state = 'open'
		and jsonb_path_query_array(k.approval, '$.documents[*].artifact_id') ?| $1
		and ((select public.dispatch_caller_reads_every_row())
			or public.dispatch_issue_or_document_visible(k.issue_key, k.artifact_id))
$$;

create function public.dispatch_person_words_to(topic text, since timestamptz) returns table (id bigint)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select e.id from public.events e
	where e.actor->>'kind' = 'user'
		and e.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
		and e.created_at >= $2
		and e.published_destinations @> array[$1]
		and ((select public.dispatch_caller_reads_every_row())
			or public.dispatch_event_row_visible(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload))
$$;

create function public.dispatch_person_words_to_at_cut(topic text, since timestamptz, cut timestamptz) returns table (id bigint)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select e.id from public.events e
	where e.actor->>'kind' = 'user'
		and e.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')
		and e.created_at >= $2 and e.created_at <= $3
		and e.published_destinations @> array[$1]
		and ((select public.dispatch_caller_reads_every_row())
			or public.dispatch_event_row_visible(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload))
$$;

create function public.dispatch_ask_answered_events(asks text[]) returns table (id bigint)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
as $$
	select r.id from (
		select e.id, e.type from public.events e
		where e.payload->>'id' = any($1)
			and e.type in ('ask.opened', 'ask.answered', 'ask.resolved', 'ask.edited')
		offset 0) r
	where r.type = 'ask.answered'
$$;
