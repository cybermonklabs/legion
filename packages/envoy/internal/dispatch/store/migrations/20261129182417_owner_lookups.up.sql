-- 20261129182417_owner_lookups.up.sql — the owner lookups of the reads at a past time and of the
-- request reads of plan D6's groups D, E and G (form F2, with F3 where no row the viewer reads
-- gives the key), INFRA-6168.
--
-- Under row security PostgreSQL uses no index for a condition that calls a function that is not
-- leakproof on a table with a policy: jsonb_object_field_text (->>) and lower are none of them, so
-- a read of events by an id in its payload (events_ask_state, events_comment_state,
-- events_message_state, events_ask_follower, events_artifact_renamed, events_ask_payload_id), and
-- a read of a content table by an author or an anchor in its jsonb, reads its whole table under
-- dispatch_app. A read of events by its owner keeps its index, but the events policy then runs its
-- rule for each event the read meets. Each function below is the read of the rows of another scope
-- that a statement keys by a row it read as its own:
--
--   F2, an owner lookup by a visible key. The statement reads, under row security, the row that
--   gives the key (an issue, a project, a repository mapping, an ask, a comment, a message, a
--   document, a delivery attempt), and passes the function only values of that row. A key taken
--   from a row the viewer sees reveals nothing hidden: every event the function reads is an event
--   of that row, whose owner is the row's owner or the row itself. The function applies no rule
--   of its own and answers only what the row's own events say of the row. A read at a past time
--   (asof's shadows) takes the cut as a second argument; its events are the ones the cut's
--   shadow would read. Three of the api's F2 functions read the rows that name the key rather
--   than its events: dispatch_document_block_anchors the comments and asks anchored to the blocks
--   of a document the statement read, dispatch_session_asks the asks of the sessions the request
--   names, and dispatch_owner_windows the embeddings windows of a document or an item the caller
--   read or writes; the statement reads each row they answer by its key under row security, so
--   one the viewer does not read stays out of the answer.
--
--   F3, owner candidates under the viewer rule, where no row the viewer reads gives the key:
--
--   - A repository mapping deleted since the cut has no row to read under row security, so
--     dispatch_repo_project_mappings_at reads the mappings at the cut as the owner and applies
--     repo_projects' own policy to each mapping it answers, in the policy's order: the R5 fast
--     path first, then the mapping's project in the viewer's list or dispatch_sees_project, so a
--     mapping it answers is one the viewer reads at the present when its repository's row stands.
--   - A person's reads of their own words and a session's newest event are keyed by the person's
--     login or the session's id, which no row gives: dispatch_session_last_event,
--     dispatch_person_answer_events, dispatch_person_ask_replies and
--     dispatch_person_direct_roots read their indexes by that key as the owner and apply their
--     table's own policy to each row, in the policy's order (the fast path first, then the
--     table's rule function: dispatch_event_row_visible, dispatch_issue_or_document_visible,
--     dispatch_message_row_visible), and answer the keys of the rows it passes alone, which the
--     statement reads under row security, so a row answered passes both.
--
--   As the F3 functions of 20261129015910 do, each reads the role its caller runs as from the
--   role setting, so the system pool reads every row.
--
-- Each event read names, in its condition, the type list of the partial index that serves it,
-- word for word, so the planner proves the index's predicate (asof's
-- TestEachEventIndexNamesTheTypesItsShadowReads holds the lists to asof's).
--
-- Each is stable, so it reads its caller's snapshot, and pins search_path to pg_catalog, public,
-- naming every table by its schema, so a caller's search_path cannot hand it another table. A
-- function that calls no rule, or only dispatch_sees_project, is parallel safe. Each answers a
-- table, so a statement reads it in a Function Scan, which its EXPLAIN names; one that answers a
-- row or none is declared at rows 1, since the planner reads no estimate through a function and
-- its default of 1000 rows would cost each probe above it as a read of a thousand events.
-- store.TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds how each runs, and
-- asof.TestTheShadowsUseTheirIndexes and api.TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole
-- hold each to its index.
--
-- This makes functions. It neither reads, rewrites nor refuses any row, and the census answers 0.
-- The release before this one names none of them, and rollback is an image rollback alone.

-- The issues shadow (asof/shadows_issues.go) and the shadows that read an issue's own payload.

-- The newest whole-issue event of the issue at the cut, by seq (events_issue_state).
create function public.dispatch_issue_state_at(issue text, cut timestamptz)
returns table (seq integer, created_at timestamptz, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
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

-- The newest issue.claimed or issue.released of the issue at the cut, by seq, and its claim
-- (events_issue_claim).
create function public.dispatch_issue_claim_at(issue text, cut timestamptz)
returns table (seq integer, claim jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.seq, e.payload->'claim' from public.events e
	where e.issue_key = $1 and e.type in ('issue.claimed', 'issue.released') and e.created_at <= $2
	order by e.seq desc limit 1
$$;

-- The latest created_at of the issue's events at the cut: the greater of its events that are not
-- whole-issue events (events_issue_activity) and its whole-issue events (events_issue_state).
create function public.dispatch_issue_changed_at(issue text, cut timestamptz)
returns table (changed_at timestamptz)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select greatest(
		(select max(e.created_at) from public.events e
			where e.issue_key = $1 and e.type not in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= $2),
		(select max(e.created_at) from public.events e
			where e.issue_key = $1 and e.type in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= $2))
$$;

-- The newest seq of the issue's events at the cut that are not whole-issue events
-- (events_issue_activity).
create function public.dispatch_issue_activity_seq_at(issue text, cut timestamptz)
returns table (seq integer)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select max(e.seq) from public.events e
	where e.issue_key = $1 and e.type not in ('issue.created', 'issue.updated', 'issue.closed') and e.created_at <= $2
$$;

-- The projects shadow (asof/shadows_settings.go).

-- How many issues of the project were created after the cut.
create function public.dispatch_project_issues_created_after(project text, cut timestamptz)
returns table (created bigint)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select count(*) from public.events e
	where e.type = 'issue.created' and e.created_at > $2 and e.payload->>'project' = $1
$$;

-- The newest seq of the project's own events at the cut.
create function public.dispatch_project_last_seq_at(project text, cut timestamptz)
returns table (seq integer)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.seq from public.events e
	where e.project_key = $1 and e.created_at <= $2
	order by e.seq desc limit 1
$$;

-- The assignee of the project's newest settings.project_default_assignee.updated at the cut, and
-- whether one is later than the cut (events_project_setting).
create function public.dispatch_project_default_assignee_at(project text, cut timestamptz)
returns table (assignee text, later boolean)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select
		(select e.payload->>'assignee' from public.events e
			where e.project_key = $1 and e.type in ('settings.project_default_assignee.updated') and e.created_at <= $2
			order by e.seq desc limit 1),
		exists (select from public.events e
			where e.project_key = $1 and e.type in ('settings.project_default_assignee.updated') and e.created_at > $2)
$$;

-- The payload of the project's newest project.created or project.updated at the cut, the payload
-- of the newest of them made at or after since, and whether one is later than the cut
-- (events_project_setting).
create function public.dispatch_project_settings_at(project text, since timestamptz, cut timestamptz)
returns table (newest jsonb, newest_since jsonb, later boolean)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select
		(select e.payload from public.events e
			where e.project_key = $1 and e.type in ('project.created', 'project.updated') and e.created_at <= $3
			order by e.seq desc limit 1),
		(select e.payload from public.events e
			where e.project_key = $1 and e.type in ('project.created', 'project.updated') and e.created_at <= $3
				and e.created_at >= $2
			order by e.seq desc limit 1),
		exists (select from public.events e
			where e.project_key = $1 and e.type in ('project.created', 'project.updated') and e.created_at > $3)
$$;

-- The repo_projects shadow: each repository's mapping as its newest settings.repo_project.updated
-- at the cut gives it, none where that event is a delete (events_repo_project), of the mappings
-- repo_projects' policy passes for the viewer (F3).
create function public.dispatch_repo_project_mappings_at(cut timestamptz)
returns table (repo text, project text, created_by jsonb, created_at timestamptz, is_default boolean, renamed_to text)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
as $$
	select m.mapping->>'repo', m.mapping->>'project', coalesce(m.mapping->'created_by', 'null'::jsonb),
		coalesce((m.mapping->>'created_at')::timestamptz, m.created_at), coalesce((m.mapping->>'default')::boolean, false),
		m.mapping->>'renamed_to'
	from (
		select distinct on (e.payload->'mapping'->>'repo')
			e.payload->'mapping' as mapping, e.payload->>'deleted' as deleted, e.created_at
		from public.events e
		where e.type = 'settings.repo_project.updated' and e.created_at <= $1
			and jsonb_typeof(e.payload->'mapping') = 'object'
		order by e.payload->'mapping'->>'repo', e.id desc
	) m
	where m.deleted is distinct from 'true'
		and ((select current_setting('role', true) is distinct from 'dispatch_app')
			or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private())
			or m.mapping->>'project' = any((select public.dispatch_viewer_sees())::text[])
			or public.dispatch_sees_project(m.mapping->>'project'))
$$;

-- Whether any settings.repo_project.updated names the repository (events_repo_project).
create function public.dispatch_repo_project_mapped(repo text)
returns table (mapped boolean)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select exists (select from public.events e
		where e.type = 'settings.repo_project.updated' and e.payload->'mapping'->>'repo' = $1)
$$;

-- The asks shadows (asof/shadows_asks.go), and the statements of an ask's wording and anchor at a
-- cut, each by the ask's id in its events' payload (events_ask_state, events_ask_follower).

-- The ask's newest state event at the cut, by id.
create function public.dispatch_ask_state_at(ask text, cut timestamptz)
returns table (id bigint, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.id, e.payload from public.events e
	where e.payload->>'id' = $1
		and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
		and e.created_at <= $2
	order by e.id desc limit 1
$$;

-- The ask's first state event after the cut, by id.
create function public.dispatch_ask_state_after(ask text, cut timestamptz)
returns table (type text, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.type, e.payload from public.events e
	where e.payload->>'id' = $1
		and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
		and e.created_at > $2
	order by e.id limit 1
$$;

-- The id of the ask's newest ask.handed_back at the cut.
create function public.dispatch_ask_handed_back_at(ask text, cut timestamptz)
returns table (id bigint)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.id from public.events e
	where e.payload->>'id' = $1 and e.type = 'ask.handed_back' and e.created_at <= $2
	order by e.id desc limit 1
$$;

-- The ask's ask.opened at the cut that a session wrote: the session, the event's id and its
-- created_at.
create function public.dispatch_ask_opened_by_session_at(ask text, cut timestamptz)
returns table (session_id text, id bigint, created_at timestamptz)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.payload->'author'->>'id', e.id, e.created_at from public.events e
	where e.payload->>'id' = $1 and e.type = 'ask.opened' and e.created_at <= $2
		and e.payload->'author'->>'kind' = 'session'
$$;

-- The ask's follows and unfollows at the cut: the session each names, whether it follows, the
-- event's id and its created_at (events_ask_follower).
create function public.dispatch_ask_follows_at(ask text, cut timestamptz)
returns table (session_id text, follows boolean, id bigint, created_at timestamptz)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
as $$
	select e.payload->>'session_id', e.type = 'ask.follower_added', e.id, e.created_at from public.events e
	where e.type in ('ask.follower_added', 'ask.follower_removed') and e.payload->>'ask_id' = $1 and e.created_at <= $2
$$;

-- The shadows of comments, messages and their deliveries (asof/shadows_posts.go), and the
-- statements of a comment's body and anchor at a cut, each by the post's id in its events'
-- payload (events_comment_state, events_message_state).

-- The comment's creating event at the cut (comment.created, or the comment.answered of a delivery
-- callback's reply), the first by id; a cut of infinity bounds nothing.
create function public.dispatch_comment_created_at(comment text, cut timestamptz)
returns table (id bigint, created_at timestamptz, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.id, e.created_at, e.payload from public.events e
	where e.payload->>'id' = $1 and e.type in ('comment.created', 'comment.answered') and e.created_at <= $2
	order by e.id limit 1
$$;

-- The comment's newest state event at the cut, by id.
create function public.dispatch_comment_state_at(comment text, cut timestamptz)
returns table (id bigint, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.id, e.payload from public.events e
	where e.payload->>'id' = $1
		and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved',
			'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
		and e.created_at <= $2
	order by e.id desc limit 1
$$;

-- The comment's first state event after the cut, by id.
create function public.dispatch_comment_state_after(comment text, cut timestamptz)
returns table (type text, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.type, e.payload from public.events e
	where e.payload->>'id' = $1
		and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved',
			'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
		and e.created_at > $2
	order by e.id limit 1
$$;

-- The comment's first edit or delete after the cut, by id.
create function public.dispatch_comment_rewrite_after(comment text, cut timestamptz)
returns table (id bigint, created_at timestamptz)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.id, e.created_at from public.events e
	where e.payload->>'id' = $1 and e.type in ('comment.edited', 'comment.deleted') and e.created_at > $2
	order by e.id limit 1
$$;

-- How many edits and deletes of the comment began at or after since and at or before the cut:
-- since is the time post_body_history began (migration 20261110224508), from which the
-- transaction of each wrote one history row. The caller reads it (asof.postHistoryBegan) and
-- passes it, so no migration names schema_migrations, which a store migrated into another
-- schema, or a census store, does not hold.
create function public.dispatch_comment_rewrites_at(comment text, cut timestamptz, since timestamptz)
returns table (rewrites bigint)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select count(*) from public.events e
	where e.payload->>'id' = $1 and e.type in ('comment.edited', 'comment.deleted')
		and e.created_at >= $3
		and e.created_at <= $2
$$;

-- The message's newest state event at the cut, by id.
create function public.dispatch_message_state_at(message text, cut timestamptz)
returns table (id bigint, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.id, e.payload from public.events e
	where e.payload->>'id' = $1
		and e.type in ('message.created', 'message.answered', 'message.edited', 'message.deleted')
		and e.created_at <= $2
	order by e.id desc limit 1
$$;

-- The message's first edit or delete after the cut, by id.
create function public.dispatch_message_rewrite_after(message text, cut timestamptz)
returns table (id bigint, created_at timestamptz)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.id, e.created_at from public.events e
	where e.payload->>'id' = $1 and e.type in ('message.edited', 'message.deleted') and e.created_at > $2
	order by e.id limit 1
$$;

-- How many edits and deletes of the message began at or after since, the time post_body_history
-- began, and at or before the cut, as dispatch_comment_rewrites_at counts a comment's.
create function public.dispatch_message_rewrites_at(message text, cut timestamptz, since timestamptz)
returns table (rewrites bigint)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select count(*) from public.events e
	where e.payload->>'id' = $1 and e.type in ('message.edited', 'message.deleted')
		and e.created_at >= $3
		and e.created_at <= $2
$$;

-- The newest comment.delivery receipt at the cut of one attempt of a comment's mention, read by
-- the comment's owner, its issue or its document, as the receipt names it (events_one_owner).
create function public.dispatch_comment_delivery_at(comment text, target text, attempt text, issue text, artifact uuid, cut timestamptz)
returns table (id bigint, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.id, e.payload from public.events e
	where e.type = 'comment.delivery' and e.payload->>'comment_id' = $1
		and e.payload->>'target' = $2 and e.payload->>'attempt' = $3
		and e.created_at <= $6 and (e.issue_key = $4 or e.artifact_id = $5)
	order by e.id desc limit 1
$$;

-- The newest message.delivery receipt at the cut of one attempt of a message: an issue message's
-- receipt is its issue's event, a direct message's an event of no owner (seq 0).
create function public.dispatch_message_delivery_at(message text, attempt text, issue text, cut timestamptz)
returns table (id bigint, payload jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.id, e.payload from public.events e
	where e.type = 'message.delivery' and e.payload->>'message_id' = $1
		and e.payload->>'attempt' = $2 and e.created_at <= $4
		and (e.issue_key = $3
			or ($3 is null and e.issue_key is null and e.seq = 0
				and e.artifact_id is null and e.project_key is null))
	order by e.id desc limit 1
$$;

-- The artifacts shadow (asof/shadows_documents.go).

-- The name the document's first artifact.renamed after the cut replaced (events_artifact_renamed).
create function public.dispatch_artifact_renamed_after(artifact text, cut timestamptz)
returns table (previous_name text)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select r.payload->>'previous_name' from public.events r
	where r.type = 'artifact.renamed' and r.payload->'artifact'->>'id' = $1 and r.created_at > $2
	order by r.id limit 1
$$;

-- The newest seq of the document's own events at the cut.
create function public.dispatch_artifact_last_seq_at(artifact uuid, cut timestamptz)
returns table (seq integer)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.seq from public.events e
	where e.artifact_id = $1 and e.created_at <= $2
	order by e.seq desc limit 1
$$;

-- The request reads of plan D6's groups D and E.

-- The newest issue.updated of the issue that moved its status into a parked status, icebox or
-- backlog, and who moved it (events_backlog_moves, whose predicate names the same conditions):
-- the priorities read's backlog fault and the issue listing's ?moved=true (api's
-- backlogMoveLateral), each given the key of an issue it read under row security.
create function public.dispatch_issue_backlog_move(issue text)
returns table (created_at timestamptz, actor jsonb)
language sql stable parallel safe rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.created_at, e.actor from public.events e
	where e.issue_key = $1 and e.type = 'issue.updated'
		and e.payload->'changed' @> '"status"'::jsonb
		and e.payload->>'status' in ('icebox', 'backlog')
	order by e.seq desc limit 1
$$;

-- The comments and asks anchored to a block of the document whose id is artifact, as its anchors
-- spell the id (asks_anchor_block_id_idx, comments_anchor_block_id_idx): a document's block
-- reference counts (api's blockReferences), given the id of a document it read under row
-- security.
create function public.dispatch_document_block_anchors(artifact text)
returns table (kind text, id uuid)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
as $$
	select 'comment', c.id from public.comments c
	where c.anchor->>'artifact_id' = $1 and c.anchor->>'block_id' is not null and c.anchor->>'block_id' <> ''
	union all
	select 'ask', k.id from public.asks k
	where k.anchor->>'artifact_id' = $1 and k.anchor->>'block_id' is not null and k.anchor->>'block_id' <> ''
$$;

-- The asks a session wrote, of each session sessions names that the caller sees, in every state
-- (asks_session_author_created_at_id_idx): the agents list's open ask counts (api's
-- agentOpenAskCounts), given the sessions the list answers the viewer, and the open asks of one
-- author session (api's listOpenAsks, ?author_session=) and the ask list's author_session filter
-- (api's listAsksV2), given the session the request names. A session no row the caller reads
-- names is kept only where the caller sees it (dispatch_session_visible, the session rule the
-- policies call, read from the role setting as the F3 functions read it), so the function answers
-- no ask of a session the caller cannot see. Each statement reads every ask it answers by its id
-- under row security, so a session's ask the viewer does not read stays out.
create function public.dispatch_session_asks(sessions text[])
returns table (id uuid)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select k.id from public.asks k
	where k.author->>'kind' = 'session' and k.author->>'id' = any(array(
		select asked from unnest($1::text[]) asked
		where (select current_setting('role', true) is distinct from 'dispatch_app')
			or public.dispatch_session_visible(asked)))
$$;

-- The embeddings windows of one owner, a document or an item named by its address, of one window
-- kind (embeddings_window_owner, whose predicate names the four kinds word for word): the block
-- states of a document's or an item's blocks (refs' BlockEmbeddingStates) and the windows a write
-- of an owner's windows drops (refs' windowsStatement), given the address of a document or an item
-- the caller read or writes under row security. The statement reads or deletes each window it
-- answers by its key under row security.
create function public.dispatch_owner_windows(kind text, owner text)
returns table (id text)
language sql stable parallel safe rows 10 security definer set search_path = pg_catalog, public
as $$
	select e.id from public.embeddings e
	where e.kind = $1 and e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
		and split_part(e.id, '#', 1) = $2
$$;

-- The results path's reads of plan D6's group G. Each compares a repository or a URL without case
-- (lower, not leakproof), so the request role reads its table whole through the comparison; each
-- of these reads its index by that comparison as the owner and answers keys alone: the primary key
-- (repo, number) of a stored pull request head, or the URL of an issue's external link, which the
-- statement reads again by that key under row security. Each applies its table's own policy to each
-- row, in the policy's order (the fast path first, then pull_request_heads' issue or repository
-- rule, or issue_external_links' issue rule), so it answers no key of a row the caller's policy
-- refuses; the statement's own condition, read again over the rows it reads, keeps its answer. A
-- read-only caller's read lays the heads its request learned from GitHub beside the stored rows
-- (delivery's answeredHeadsRelation), and only its stored arm reads through these, so a head the
-- request learned from GitHub alone stays in its answer.

-- The stored heads of a repository, compared without case, at one head commit
-- (pull_request_heads_repo_head): delivery's HeadStoredAt, given a repository and a commit of a
-- result of an issue the caller read.
create function public.dispatch_pull_request_heads_at_commit(repository text, head_commit text)
returns table (repo text, number integer)
language sql stable rows 1 security definer set search_path = pg_catalog, public
as $$
	select h.repo, h.number from public.pull_request_heads h
	where lower(h.repo) = lower($1) and h.head_sha = $2
		and ((select current_setting('role', true) is distinct from 'dispatch_app')
			or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private())
			or (case when h.issue_key is not null then public.dispatch_issue_visible(h.issue_key)
				else public.dispatch_repo_visible(h.repo) end))
$$;

-- The stored head of one pull request of a repository compared without case
-- (pull_request_heads_repo_head's leading column): the linked heads of an issue (delivery's
-- linkedHeadJoin, given each pull request the issue's external links name) and a merged pull
-- request's row (delivery's MergedPullRequestOf, given a pull request of a head the caller read).
create function public.dispatch_pull_request_head_of(repository text, pull integer)
returns table (repo text, number integer)
language sql stable rows 1 security definer set search_path = pg_catalog, public
as $$
	select h.repo, h.number from public.pull_request_heads h
	where lower(h.repo) = lower($1) and h.number = $2
		and ((select current_setting('role', true) is distinct from 'dispatch_app')
			or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private())
			or (case when h.issue_key is not null then public.dispatch_issue_visible(h.issue_key)
				else public.dispatch_repo_visible(h.repo) end))
$$;

-- The stored merged heads of a repository, compared without case, whose head was one branch
-- (pull_request_heads_merged_head_ref, whose predicate names the same state): delivery's
-- LandingOf, given a repository and a branch of a merge the caller read.
create function public.dispatch_pull_request_heads_merged_from(repository text, branch text)
returns table (repo text, number integer)
language sql stable rows 1 security definer set search_path = pg_catalog, public
as $$
	select h.repo, h.number from public.pull_request_heads h
	where lower(h.repo) = lower($1) and h.head_ref = $2 and h.state = 'merged'
		and ((select current_setting('role', true) is distinct from 'dispatch_app')
			or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private())
			or (case when h.issue_key is not null then public.dispatch_issue_visible(h.issue_key)
				else public.dispatch_repo_visible(h.repo) end))
$$;

-- The external links whose URL, lower-cased, is one of spellings (issue_external_links_url_lower):
-- delivery's attributionCandidates, given the spellings of a pull request's URL or of a GitHub
-- issue its text cites.
create function public.dispatch_issue_links_at_url(spellings text[])
returns table (url text)
language sql stable rows 1 security definer set search_path = pg_catalog, public
as $$
	select l.url from public.issue_external_links l
	where lower(l.url) = any($1)
		and ((select current_setting('role', true) is distinct from 'dispatch_app')
			or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private())
			or public.dispatch_issue_visible(l.issue_key))
$$;

-- The rest are form F3: a person's reads of their own words, and the newest event of a session,
-- whose keys no row the viewer reads gives. Each applies its table's policy itself, in the
-- policy's order, and answers keys alone, which the statement reads under row security.

-- The newest event a session wrote that events' policy passes (events_session_actor_created_at_idx):
-- the agents list's last activity and the known sessions (api's agentLastActivityQuery and
-- knownSessionsStatement).
create function public.dispatch_session_last_event(session text)
returns table (id bigint)
language sql stable rows 1 security definer set search_path = pg_catalog, public
as $$
	select e.id from public.events e
	where e.actor->>'kind' = 'session' and e.actor->>'id' = $1
		and ((select current_setting('role', true) is distinct from 'dispatch_app')
			or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private())
			or public.dispatch_event_row_visible(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload))
	order by e.created_at desc limit 1
$$;

-- The ask.answered events a person wrote, by the canonical login (user_threads_login), that
-- events' policy passes (events_ask_answered_by_user): a person's answers (api's readMyAnswers).
create function public.dispatch_person_answer_events(login text)
returns table (id bigint)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select e.id from public.events e
	where e.type = 'ask.answered' and e.actor->>'kind' = 'user'
		and public.user_threads_login(e.actor->>'id') = $1
		and ((select current_setting('role', true) is distinct from 'dispatch_app')
			or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private())
			or public.dispatch_event_row_visible(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload))
$$;

-- The replies on asks a person wrote, by the canonical login, that comments' policy passes
-- (comments_ask_replies_by_user): a person's answers (api's readMyAnswers).
create function public.dispatch_person_ask_replies(login text)
returns table (id uuid)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select c.id from public.comments c
	where c.ask_id is not null and c.author->>'kind' = 'user'
		and public.user_threads_login(c.author->>'id') = $1
		and ((select current_setting('role', true) is distinct from 'dispatch_app')
			or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private())
			or public.dispatch_issue_or_document_visible(c.issue_key, c.artifact_id))
$$;

-- The direct messages a person sent to a session, the roots of their conversations, by the
-- lower-cased login, of one session or (null) of every one, that messages' policy passes
-- (messages_direct_roots): a person's Agent replies (api's unreadDirectRepliesCTE and
-- myAgentRootFilter's reads).
create function public.dispatch_person_direct_roots(login text, session text)
returns table (id uuid)
language sql stable rows 10 security definer set search_path = pg_catalog, public
as $$
	select m.id from public.messages m
	where m.issue_key is null and m.in_reply_to is null and m.target like 'session:%'
		and m.author->>'kind' = 'user' and lower(m.author->>'id') = $1
		and ($2 is null or m.target = 'session:' || $2)
		and ((select current_setting('role', true) is distinct from 'dispatch_app')
			or (select public.dispatch_viewer_open() and not public.dispatch_viewer_private())
			or public.dispatch_message_row_visible(m.id, m.issue_key, m.author, m.target, m.in_reply_to))
$$;
