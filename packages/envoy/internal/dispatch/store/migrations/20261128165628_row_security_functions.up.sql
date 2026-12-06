-- 20261128165628_row_security_functions.up.sql — the readers of the viewer settings, the owner-run project and repository rules, and the owner-run rule and trigger functions (INFRA-6168).
--
-- Row security (the migrations after this one) decides each row a request reads or writes by the
-- viewer the request pool's settings statement sends at the start of every viewer transaction:
-- dispatch.viewer_sees (the projects the viewer sees, comma-joined), dispatch.viewer_person,
-- dispatch.viewer_open, dispatch.viewer_session, dispatch.viewer_private and
-- dispatch.viewer_credential (the request's caller as {"kind", "id", "owner", "service"}, the four
-- fields model.Actor.SameCredential compares), and role dispatch_app. Each setting has one reader
-- here, stable, reading it with nullif(current_setting(name, true), '') and failing closed where it
-- is unset or '' (a connection reused after a viewer's transaction reads ''): no project seen, not
-- open, no person, no session, a deployment read as one that holds a private project, which takes
-- no fast path, and no caller, which the going rule matches to no author. dispatch_request_role
-- says whether the statement runs as dispatch_app, the one role every policy holds to its
-- predicate, and dispatch_viewer is the viewer in the shape the access clauses read ({"person",
-- "session", "open", "sees", "private"}, with "all" false). Policies and the owner-run functions
-- read the viewer through these alone. A later rename of a setting adds the new name first: two
-- builds read these while a release rolls.
--
-- dispatch_sees_project(project) is the project rule every policy but projects' asks: the viewer
-- sees the project, or the viewer is open and the project is public, so an open viewer sees every
-- public project, one made in its own request among them, and a limited member, who is never open,
-- sees only the projects it is listed on. It probes projects by its primary key as its owner
-- (security definer), so no policy reads projects under row security and none recurses.
-- dispatch_repo_visible(repo) is the repository rule, of the delivery tables' policies and of the
-- GitHub proxy: an open viewer of a deployment with no private project reads every repository;
-- otherwise a viewer reads a repository an issue of a project it sees resolves to (an issue's own
-- repository, an ancestor's, or its project's default repository where an issue names none), and
-- an open viewer one that no issue of any project resolves to. It compares repositories without
-- case, as GitHub does, by the lower case form of the name it is given, which is the form both
-- columns it reads hold: projects.default_repo by its check, and issues.repo by the check
-- issues_repo_lower (20261130181114, validated in 20261130181127), so the read keeps issues_repo.
-- pull_request_heads and the delivery tables keep GitHub's own spelling. Both read every project
-- and issue as their owner and answer only whether the viewer may read the row.
--
-- Four more owner-run rules decide the rows whose rule reads another policy's table, so no
-- policy reads such a table under row security (two policies that read each other's tables would
-- recurse) and no rule skips a row the viewer may not read. Each starts with the R5 fast path.
-- dispatch_node_visible is a graph node's rule by its kind (refs' node scopes): an issue, a
-- document, an ask, a comment, a message or a document's block by its project (the project rule),
-- else its parties (access.PartyClause), else no viewer; an ask's, a comment's or a message's block
-- by its item's node; a component by the project its address names; a person, a session and a
-- role by access.PersonClause, access.SessionClause and access.RoleClause over the node's id (the
-- role's reads its held_by tuples as the owner); a page by its session's or its role's rule; the
-- block schema's own nodes (supertag, attribute) to every viewer that is set - open, or with a
-- person, a session or any project it sees - and to no transaction that set no viewer, which
-- reads every reader's fail-closed default; and a kind it does not know to
-- no viewer. dispatch_tuple_end_visible is that rule over the node an end of a tuple names, read
-- as the owner. Both are declared at a high cost, and each policy that calls them tests the fast
-- path first, so a deployment with no private project calls neither for any row. Both are
-- plpgsql, which runs the statement of the one kind a call names: a policy calls them for each
-- row it tests (twice a tuple), and as one SQL statement holding every kind's clause each call
-- started the subplans of every kind, about 80 microseconds a call where the branch it takes
-- costs under 10, which an issue's create, writing a node and several tuples for each block of
-- its spec, paid hundreds of times as dispatch_app while a project was private.
-- dispatch_broadcast_visible is access.BroadcastClause, which reads the broadcast and every copy
-- of it as the owner; a broadcast its own insert writes, which no row holds yet and no copy
-- follows, passes an open viewer and its sender, as the clause would once it is stored. It folds
-- the author's login (dispatch_canonical_login) before it compares it with the viewer's person.
-- dispatch_workflow_node_visible judges a workflow node by the issue it is part of, its issue
-- attribute or else its part_of tuple, read as the owner, through the project rule; the store
-- inserts a node holding its issue attribute alone (workflowstore's putNode), so the rule judges
-- it by that issue from its first statement, and a node that names no issue passes only the viewer
-- whose session or person made it.
-- dispatch_message_visible judges a message on no issue by its conversation's parties
-- (access.PartyClause): its node's, read as the owner, else those graphstore.ThreadParties gives
-- it from its thread root's author and target (read up in_reply_to as the owner), or its own
-- where it answers nothing, so a message whose node is not written yet passes its writer and the
-- viewers its parties admit, and no other.
-- dispatch_repo_visible follows refs.IssueRepoTerms: an issue resolves to the repository the
-- nearest issue of its own project on its parent chain names, else its project's default
-- repository, so every repository an issue of a project names is one an issue of that project
-- resolves to, and the project's default repository is read as one too. An open viewer also reads
-- a repository no issue of any project resolves to: no issue names it, and no issue of a project
-- whose default it is has a chain (within that project) that names none.
--
-- The functions a policy calls, and the trigger functions that read or write rows of another scope,
-- run as their owner: session_clause_visible and session_content_visible (which access.SessionClause
-- and access.SessionContentClause ask, so the policies that bind them), record_project_made_private
-- and sync_route_roster_session_projects (which record reached projects of sessions the writer does
-- not see), projects_session_projects_swept (which sweeps every session's pairs of a deleted
-- project), and user_threads_record (whose reply moves every other participant's row). Each is
-- replaced as security definer with search_path pinned to pg_catalog, public, so a caller's
-- search_path cannot hand it a table or a function of another schema, and names every table by its
-- schema. Each body is the one it replaces: session_content_visible's and
-- record_project_made_private's are what access.sessionContentFunctionBody and
-- access.projectMadePrivateFunctionBody render (access.TestTheContentFunctionIsTheBodyGoRenders,
-- TestTheMadePrivateTriggerIsTheBodyGoRenders), and projects_session_projects_swept's and
-- user_threads_record's name their tables and user_threads_login by schema.
-- store.TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds every function of
-- schema public to how it runs.
--
-- This makes and replaces functions. It neither reads, rewrites nor refuses any row, and the census
-- answers 0. The release before this one names none of the new functions and calls the replaced
-- ones by the same names and arguments, and as their owner each answers it as before, since the
-- owner meets no policy; rollback is an image rollback alone.

create function public.dispatch_viewer_sees() returns text[]
language sql stable parallel safe
as $$
	select coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}'::text[])
$$;

create function public.dispatch_viewer_open() returns boolean
language sql stable parallel safe
as $$
	select coalesce(nullif(current_setting('dispatch.viewer_open', true), '')::boolean, false)
$$;

create function public.dispatch_viewer_person() returns text
language sql stable parallel safe
as $$
	select nullif(current_setting('dispatch.viewer_person', true), '')
$$;

create function public.dispatch_viewer_session() returns text
language sql stable parallel safe
as $$
	select nullif(current_setting('dispatch.viewer_session', true), '')
$$;

create function public.dispatch_viewer_private() returns boolean
language sql stable parallel safe
as $$
	select coalesce(nullif(current_setting('dispatch.viewer_private', true), '')::boolean, true)
$$;

create function public.dispatch_viewer_credential() returns jsonb
language sql stable parallel safe
as $$
	select nullif(current_setting('dispatch.viewer_credential', true), '')::jsonb
$$;

create function public.dispatch_request_role() returns boolean
language sql stable parallel safe
as $$
	select current_user = 'dispatch_app'
$$;

create function public.dispatch_viewer() returns jsonb
language sql stable parallel safe
as $$
	select jsonb_build_object(
		'person', public.dispatch_viewer_person(),
		'session', public.dispatch_viewer_session(),
		'open', public.dispatch_viewer_open(),
		'sees', to_jsonb(public.dispatch_viewer_sees()),
		'private', public.dispatch_viewer_private(),
		'all', false)
$$;

-- dispatch_canonical_login is a login in its canonical form, model.CanonicalLogin's rule: every
-- Unicode white space trimmed from both ends and the ASCII letters lowered, nothing else. Its body
-- is graphcensus.CanonicalLoginSQL over its argument
-- (store.TestDispatchCanonicalLoginIsCanonicalLoginSQL holds it to it), which builds each white
-- space character it trims with chr() from its code point. The body is ASCII, so creating this
-- function does not fail in a database whose encoding cannot hold those characters, such as
-- SQL_ASCII, which store.TestTheMigrationRefusesADatabaseItCannotRead migrates through this file
-- before 20261130131125 refuses it; calling the function there can still fail, as chr() raises
-- for a code point too large for the encoding (above 127, or 255 in a single-byte one).
-- user_threads_login and Postgres's lower() fold a non-ASCII letter too (U+212A KELVIN SIGN to
-- "k") and trim ASCII space alone, so a login put through either can name a person other than the
-- one graphstore names a party and access.Resolve names the viewer's person. Each rule below that
-- compares a stored login with the viewer's person or the viewer's caller puts it through this one
-- function. It is SQL, immutable, neither security definer nor SET, so the statement that calls it
-- inlines it, and the planner folds the chr() calls, all immutable, to one constant.
create function public.dispatch_canonical_login(login text) returns text
language sql immutable parallel safe
as $$select translate(btrim($1, chr(9) || chr(10) || chr(11) || chr(12) || chr(13) || chr(32) || chr(133) || chr(160) || chr(5760) || chr(8192) || chr(8193) || chr(8194) || chr(8195) || chr(8196) || chr(8197) || chr(8198) || chr(8199) || chr(8200) || chr(8201) || chr(8202) || chr(8232) || chr(8233) || chr(8239) || chr(8287) || chr(12288)), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')$$;

-- dispatch_sees_project is the last arm of the project rule in every policy that asks it, after
-- the fast path (dispatch_viewer_open and not dispatch_viewer_private) and the viewer's own list
-- (dispatch_viewer_sees). Those arms are init plans, run at execution, so no plan can tell that
-- they answer first, and it costs every row it reads this call. At the default cost of a SQL
-- function, 100 operators, a generic plan, which does not know how many rows a parameter selects,
-- probes an index for each row it walks rather than hash the table once, and reads several times
-- the buffers of the plan made for its values (the priorities read with a project named,
-- api.TestThePrioritiesReadKeepsItsPlansWithAProjectNamed). It is declared at the cost the rule
-- functions a policy calls are (session_clause_visible, session_content_visible), which keeps
-- the plans of the request role the owner's.
create function public.dispatch_sees_project(project text) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce($1 = any(public.dispatch_viewer_sees())
		or (public.dispatch_viewer_open() and exists (
			select 1 from public.projects seen
			where seen.key = $1 and seen.visibility = 'public')), false)
$$;

-- A going request (going_requests) whose project names a project passes the project rule
-- (dispatch_sees_project); one whose project is '' (a question about every project) or names no
-- project passes only its own author, by the test api's goingRunIsTheCallers applies to a run's
-- reader: the author names a credential (an id, an owner or a workload, as
-- graphstore.NamesCredential asks) and is the same credential as the viewer's caller
-- (dispatch_viewer_credential), as model.Actor.SameCredential compares them: the same kind; the
-- same id, in its canonical login form for kind user and byte for byte otherwise; owners both unset
-- or the same canonical login; workloads both unset or the same bytes. A login is canonical by
-- model.CanonicalLogin's rule (dispatch_canonical_login). A viewer with no caller set matches no
-- author. It reads projects as the owner, so whether a key names a hidden project is decided here
-- and never shown.
create function public.dispatch_going_request_visible(project text, author jsonb) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce(case
		when $1 <> '' and exists (select 1 from public.projects named where named.key = $1)
			then public.dispatch_sees_project($1)
		else caller.credential is not null
			and (coalesce($2->>'id', '') <> '' or coalesce($2->>'owner', '') <> '' or coalesce($2->>'service', '') <> '')
			and coalesce($2->>'kind', '') = coalesce(caller.credential->>'kind', '')
			and case when coalesce($2->>'kind', '') = 'user'
				then public.dispatch_canonical_login(coalesce($2->>'id', ''))
					= public.dispatch_canonical_login(coalesce(caller.credential->>'id', ''))
				else coalesce($2->>'id', '') = coalesce(caller.credential->>'id', '') end
			and (($2->>'owner' is null and caller.credential->>'owner' is null)
				or public.dispatch_canonical_login($2->>'owner') = public.dispatch_canonical_login(caller.credential->>'owner'))
			and (($2->>'service' is null and caller.credential->>'service' is null) or $2->>'service' = caller.credential->>'service')
	end, false)
	from (select public.dispatch_viewer_credential() as credential) caller
$$;

create function public.dispatch_going_request_id_visible(request_id uuid) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select exists (
		select 1 from public.going_requests seen
		where seen.id = $1 and public.dispatch_going_request_visible(seen.project, seen.author))
$$;

create function public.dispatch_repo_visible(repo text) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce($1 is not null and (
		(public.dispatch_viewer_open() and not public.dispatch_viewer_private())
		or exists (
			select 1 from public.projects seen
			where (seen.key = any(public.dispatch_viewer_sees())
					or (public.dispatch_viewer_open() and seen.visibility = 'public'))
				and (seen.default_repo = lower($1) or exists (
					select 1 from public.issues resolved
					where resolved.repo = lower($1) and resolved.project_key = seen.key)))
		or (public.dispatch_viewer_open()
			and not exists (select 1 from public.issues resolved where resolved.repo = lower($1))
			and not exists (
				with recursive chain as (
					select i.key as start, i.parent_key, i.repo, i.project_key, 0 as depth
					from public.issues i join public.projects defaulting
						on defaulting.key = i.project_key and defaulting.default_repo = lower($1)
					union all
					select c.start, p.parent_key, p.repo, c.project_key, c.depth + 1
					from chain c join public.issues p on p.key = c.parent_key and p.project_key = c.project_key
					where c.repo is null and c.depth < 32)
				select 1 from chain c group by c.start having bool_and(c.repo is null)))), false)
$$;

-- Owner-run slow-path helpers for child and polymorphic policies. Each policy tests the R5 fast
-- path (not dispatch_request_role(), and dispatch_viewer_open() and not dispatch_viewer_private(),
-- each an InitPlan Postgres decides once per statement) before it calls its helper, so a statement
-- of an open viewer in a deployment that holds no private project calls none of them for any row.
-- Behind those arms the slow path is a function Postgres never inlines (security definer, with a
-- pinned search_path), so a policy that reads a parent table does not expand the parent's policy,
-- and that policy's own reads of its parents, into the statement: written inline, a statement on a
-- document's child table carried the whole tree of policies of the issue, the document, the
-- session rules and the comment or ask it names, thousands of init plans and subplans that each
-- statement planned and that each connection kept in its cached plans (about 550 KiB a statement,
-- 30 times the owner's, and 10 to 130 ms of planning for a read the owner plans in 0.4 ms). Each
-- helper answers what the policy it replaces answered, by the same clauses, and is declared at the
-- cost the other rule functions a policy calls are (dispatch_sees_project, session_clause_visible,
-- session_content_visible), so a generic plan reads the table as the owner's does.
create function public.dispatch_session_visible(session_id text) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select /* project access: SessionClause */ coalesce((coalesce((viewer.v::jsonb->>'all')::boolean, false) or ($1) = viewer.v::jsonb->>'session'
		or (coalesce((viewer.v::jsonb->>'open')::boolean, false) and not coalesce((viewer.v::jsonb->>'private')::boolean, false))
		or public.session_clause_visible(($1), viewer.v::jsonb,
			case when coalesce((viewer.v::jsonb->>'private')::boolean, false) then exists (
				select 1 from public.session_projects_filled
				offset 0)
			else true end)), false)
	from (select public.dispatch_viewer() as v) viewer
$$;

-- dispatch_session_content_visible is access.SessionContentClause over the viewer, the second rule
-- a session party of a conversation is held to beside dispatch_session_visible.
create function public.dispatch_session_content_visible(session_id text) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select /* project access: SessionContentClause */ coalesce((coalesce((viewer.v::jsonb->>'all')::boolean, false) or ($1) = viewer.v::jsonb->>'session'
		or (coalesce((viewer.v::jsonb->>'open')::boolean, false) and not coalesce((viewer.v::jsonb->>'private')::boolean, false))
		or public.session_content_visible(($1), viewer.v::jsonb)), false)
	from (select public.dispatch_viewer() as v) viewer
$$;

-- dispatch_party_visible is access.PartyClause over the viewer: each session party of a
-- conversation must pass both session rules above, and a NULL party is one the viewer does not
-- see, but where an open viewer reads every row (no project is private).
create function public.dispatch_party_visible(parties text[]) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select /* project access: PartyClause */ coalesce((coalesce((viewer.v::jsonb->>'all')::boolean, false)
		or ((('person:' || (viewer.v::jsonb->>'person')) = any($1)
				or ('session:' || (viewer.v::jsonb->>'session')) = any($1)
				or (coalesce((viewer.v::jsonb->>'open')::boolean, false) and (not coalesce((viewer.v::jsonb->>'private')::boolean, false) or coalesce(cardinality($1), 0) > 0))
				or (not coalesce((viewer.v::jsonb->>'open')::boolean, false) and coalesce(cardinality($1), 0) > 0 and not exists (
					select 1 from unnest($1) party
					where party is null or party not like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest($1) party
				where (party is null and not (coalesce((viewer.v::jsonb->>'open')::boolean, false) and not coalesce((viewer.v::jsonb->>'private')::boolean, false)))
					or (party like 'session:%' and not (public.dispatch_session_visible(substr(party, 9)) and public.dispatch_session_content_visible(substr(party, 9))))
				offset 0))), false)
	from (select public.dispatch_viewer() as v) viewer
$$;

-- dispatch_role_visible is access.RoleClause over the viewer for the role named role_name.
create function public.dispatch_role_visible(role_name text) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select /* project access: RoleClause */ coalesce((coalesce((viewer.v::jsonb->>'all')::boolean, false)
			or (/* project access: RoleProjectClause */ coalesce((not (coalesce((viewer.v::jsonb->>'private')::boolean, false) and exists (
				select 1 from public.projects hidden
				where hidden.key = (translate(substring(($1) from '^legion-([a-z][a-z0-9]{1,9})-.'), 'abcdefghijklmnopqrstuvwxyz', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ')) and hidden.visibility = 'private'
					and not /* project access: ProjectClause */ coalesce((coalesce((viewer.v::jsonb->>'all')::boolean, false) or (viewer.v::jsonb->'sees') ? (hidden.key)), false)
				offset 0))), false)
				and ((coalesce((viewer.v::jsonb->>'open')::boolean, false) and (not coalesce((viewer.v::jsonb->>'private')::boolean, false) or not exists (
					select 1 from public.graph_tuples holder
					where holder.from_kind = 'role' and holder.from_id = ($1) and holder.kind = 'held_by'
						and holder.to_kind = 'session' and holder.asserted
						and not exists (
							select 1 from public.graph_tuples later
							where later.from_kind = holder.from_kind and later.from_id = holder.from_id
								and later.kind = holder.kind and later.to_kind = holder.to_kind
								and later.to_id = holder.to_id and later.seq > holder.seq
							offset 0)
						and not public.dispatch_session_visible(holder.to_id)
					offset 0))) or exists (
					select 1 from public.graph_tuples holder
					where holder.from_kind = 'role' and holder.from_id = ($1) and holder.kind = 'held_by'
						and holder.to_kind = 'session' and holder.asserted
						and not exists (
							select 1 from public.graph_tuples later
							where later.from_kind = holder.from_kind and later.from_id = holder.from_id
								and later.kind = holder.kind and later.to_kind = holder.to_kind
								and later.to_id = holder.to_id and later.seq > holder.seq
							offset 0)
						and public.dispatch_session_visible(holder.to_id)
					offset 0)))), false)
	from (select public.dispatch_viewer() as v) viewer
$$;

-- dispatch_uuid_of is the uuid a text holds, null for a text that is no uuid, so a rule that
-- looks a row up by a key held in text never casts a key that is not one.
create function public.dispatch_uuid_of(value text) returns uuid
language sql immutable parallel safe
as $$
	select case when $1 ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then $1::uuid end
$$;

create function public.dispatch_issue_visible(issue_key text) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select exists (
		select 1 from public.issues seen
		where seen.key = $1 and public.dispatch_sees_project(seen.project_key))
$$;

create function public.dispatch_artifact_row_visible(issue_key text, project_key text, session_id text) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce(case
		when $1 is not null then public.dispatch_issue_visible($1)
		when $2 is not null then public.dispatch_sees_project($2)
		else public.dispatch_party_visible(array['session:' || $3])
	end, false)
$$;

create function public.dispatch_artifact_visible(artifact_id uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select exists (
		select 1 from public.artifacts seen
		where seen.id = $1 and public.dispatch_artifact_row_visible(seen.issue_key, seen.project_key, seen.session_id))
$$;

-- dispatch_issue_or_document_visible is the rule of a row that belongs to an issue, else to a
-- document: the asks, the comments and the comment watermarks. The row's own policy and every
-- policy of a row that belongs to such a row (dispatch_comment_visible, dispatch_ask_visible) ask
-- this one function.
create function public.dispatch_issue_or_document_visible(issue_key text, artifact_id uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce(case when $1 is not null then public.dispatch_issue_visible($1)
		else public.dispatch_artifact_visible($2) end, false)
$$;

-- dispatch_issue_or_repo_visible is the rule of a pull request: one with an issue by the issue,
-- one with none by its repository (dispatch_repo_visible). pull_request_heads' and
-- delivery_pull_requests' policies and the owner lookups of pull_request_heads ask this one
-- function. It is parallel safe as the two rules it asks are, so a statement over either table
-- keeps the parallel plans its policy's own arms allowed.
create function public.dispatch_issue_or_repo_visible(issue_key text, repo text) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce(case when $1 is not null then public.dispatch_issue_visible($1)
		else public.dispatch_repo_visible($2) end, false)
$$;

create function public.dispatch_comment_visible(comment_id uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select exists (
		select 1 from public.comments seen
		where seen.id = $1 and public.dispatch_issue_or_document_visible(seen.issue_key, seen.artifact_id))
$$;

create function public.dispatch_ask_visible(ask_id uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select exists (
		select 1 from public.asks seen
		where seen.id = $1 and public.dispatch_issue_or_document_visible(seen.issue_key, seen.artifact_id))
$$;

create function public.dispatch_event_row_visible(project_key text, issue_key text, artifact_id uuid, event_type text, payload jsonb) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce(case
		when $1 is not null then public.dispatch_sees_project($1)
		when $2 is not null then public.dispatch_issue_visible($2)
		when $3 is not null then public.dispatch_artifact_visible($3)
		when $4 in ('priority.updated', 'access_group.changed') then public.dispatch_viewer_open()
		else public.dispatch_session_content_visible(case when $5->>'target' like 'session:%' then substr($5->>'target', 9) else $5->>'session_id' end)
	end, false)
$$;

create function public.dispatch_event_visible(event_id bigint) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select exists (
		select 1 from public.events seen
		where seen.id = $1 and public.dispatch_event_row_visible(seen.project_key, seen.issue_key, seen.artifact_id, seen.type, seen.payload))
$$;

create function public.dispatch_check_result_visible(result_id uuid) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select exists (
		select 1 from public.check_results seen
		where seen.id = $1 and public.dispatch_issue_visible(seen.issue_key))
$$;

create function public.dispatch_priority_tuple_visible(from_kind text, from_id text, to_kind text, to_id text) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce(
		(case $1
			when 'priority' then public.dispatch_viewer_open()
			when 'issue' then public.dispatch_issue_visible($2)
			when 'value' then true
			else false end)
		and (case $3
			when 'priority' then public.dispatch_viewer_open()
			when 'issue' then public.dispatch_issue_visible($4)
			when 'value' then true
			else false end), false)
$$;

create function public.dispatch_node_visible(node_kind text, node_id text, node_project text, node_parties text[]) returns boolean
language plpgsql stable cost 10000 security definer set search_path = pg_catalog, public
as $$
declare
	owner_found boolean;
	owner_project text;
	owner_parties text[];
	viewer jsonb;
begin
	if public.dispatch_viewer_open() and not public.dispatch_viewer_private() then
		return true;
	end if;
	case node_kind
	when 'issue', 'artifact', 'ask', 'comment', 'message', 'block' then
		return coalesce(case when node_project is not null then public.dispatch_sees_project(node_project)
			when node_parties is not null then public.dispatch_party_visible(node_parties)
			else false end, false);
	when 'ask_block', 'comment_block', 'message_block' then
		select true, owner_item.project_key, owner_item.parties into owner_found, owner_project, owner_parties
		from public.graph_nodes owner_item
		where owner_item.kind = split_part(split_part(node_id, '#', 1), '/', 1) and owner_item.id = split_part(split_part(node_id, '#', 1), '/', 2);
		return coalesce(owner_found and case when owner_project is not null then public.dispatch_sees_project(owner_project)
			when owner_parties is not null then public.dispatch_party_visible(owner_parties)
			else false end, false);
	when 'component' then
		return coalesce(public.dispatch_sees_project(split_part(node_id, '/', 1)), false);
	when 'person' then
		viewer := public.dispatch_viewer();
		return /* project access: PersonClause */ coalesce((coalesce((viewer->>'all')::boolean, false) or coalesce((viewer->>'open')::boolean, false) or (node_id) = viewer->>'person'
				or exists (
					select 1 from jsonb_array_elements_text(viewer->'sees') as sees (key)
					join public.projects seen on seen.key = sees.key
					where /* project access: PersonSeesProjectSQL */ (seen.owner = (node_id)
				or exists (
					select 1 from public.project_access listed
					where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = (node_id)
					offset 0)
				or exists (
					select 1
					from public.project_access listed
					join public.access_group_members member on member.group_name = listed.principal
					where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = (node_id)
					offset 0)
				or (seen.visibility = 'public' and (select person_kind.member_kind from public.people person_kind where person_kind.email = (node_id)) = 'full'))
					offset 0)), false);
	when 'session' then
		return coalesce(public.dispatch_session_visible(node_id), false);
	when 'role' then
		return coalesce(public.dispatch_role_visible(node_id), false);
	when 'page' then
		return coalesce(case split_part(node_id, '/', 1)
			when 'session' then public.dispatch_session_visible(substr(node_id, 9))
			when 'role' then public.dispatch_role_visible(substr(node_id, 6))
			else false end, false);
	when 'supertag', 'attribute' then
		return coalesce(public.dispatch_viewer_open() or public.dispatch_viewer_person() is not null
			or public.dispatch_viewer_session() is not null or coalesce(cardinality(public.dispatch_viewer_sees()), 0) > 0, false);
	else
		return false;
	end case;
end;
$$;

create function public.dispatch_tuple_end_visible(end_kind text, end_id text) returns boolean
language plpgsql stable cost 10000 security definer set search_path = pg_catalog, public
as $$
declare
	held_project text;
	held_parties text[];
begin
	if public.dispatch_viewer_open() and not public.dispatch_viewer_private() then
		return true;
	end if;
	select held.project_key, held.parties into held_project, held_parties
	from public.graph_nodes held
	where held.kind = end_kind and held.id = end_id;
	return public.dispatch_node_visible(end_kind, end_id, held_project, held_parties);
end;
$$;

create function public.dispatch_broadcast_visible(broadcast_id uuid, broadcast_author jsonb) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or case
		when exists (select 1 from public.broadcasts stored where stored.id = $1) then /* project access: BroadcastClause */ coalesce(exists (
				select 1 from public.broadcasts clause_broadcast
				where clause_broadcast.id = ($1)
					and (coalesce((viewer.v::jsonb->>'open')::boolean, false) or (clause_broadcast.author->>'kind' = 'user' and public.dispatch_canonical_login(clause_broadcast.author->>'id') = viewer.v::jsonb->>'person'))
					and not exists (
						select 1 from public.messages clause_broadcast_copy
						where clause_broadcast_copy.broadcast_id = clause_broadcast.id
							and not public.dispatch_session_visible(substr(clause_broadcast_copy.target, 9))
						offset 0)
				offset 0), false)
		else (coalesce((viewer.v::jsonb->>'open')::boolean, false)
			or ($2->>'kind' = 'user' and public.dispatch_canonical_login($2->>'id') = viewer.v::jsonb->>'person')) end, false)
	from (select public.dispatch_viewer() as v) viewer
$$;

create function public.dispatch_workflow_node_visible(node_kind text, node_id text, node_attributes jsonb, node_made_by jsonb) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or case
		when node.issue is not null then exists (
			select 1 from public.issues part_of
			where part_of.key = node.issue and public.dispatch_sees_project(part_of.project_key))
		else ($4->>'kind' = 'session' and $4->>'id' = public.dispatch_viewer_session())
			or ($4->>'kind' = 'user' and public.dispatch_canonical_login($4->>'id') = public.dispatch_viewer_person())
			or public.dispatch_canonical_login($4->>'owner') = public.dispatch_viewer_person() end, false)
	from (select coalesce($3->>'issue', (
		select part_of.to_id from public.workflow_tuples part_of
		where part_of.from_kind = $1 and part_of.from_id = $2 and part_of.kind = 'part_of' and part_of.to_kind = 'issue'
		order by part_of.seq desc limit 1)) as issue) node
$$;
create function public.dispatch_workflow_tuple_visible(from_kind text, from_id text) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select exists (
		select 1 from public.workflow_nodes seen
		where seen.kind = $1 and seen.id = $2
			and public.dispatch_workflow_node_visible(seen.kind, seen.id, seen.attributes, seen.made_by))
$$;

create function public.dispatch_message_visible(message_id uuid, message_author jsonb, message_target text, message_in_reply_to uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or public.dispatch_party_visible(scope.parties), false)
	from (select coalesce(
		(select stated.parties from public.graph_nodes stated where stated.kind = 'message' and stated.id = $1::text),
		(with recursive thread as (
				select m.id, m.in_reply_to, m.author, m.target from public.messages m where m.id = $4
				union all
				select m.id, m.in_reply_to, m.author, m.target from public.messages m join thread t on m.id = t.in_reply_to)
			select array_remove(array[case when root.author->>'kind' = 'user' and coalesce(root.author->>'id', '') <> '' then 'person:' || public.dispatch_canonical_login(root.author->>'id')
			when root.author->>'kind' = 'session' and coalesce(root.author->>'id', '') <> '' then 'session:' || (root.author->>'id')
			when coalesce(root.author->>'owner', '') <> '' then 'person:' || public.dispatch_canonical_login(root.author->>'owner') end, nullif(root.target, '')], null)
			from thread root where root.in_reply_to is null limit 1),
		array_remove(array[case when $2->>'kind' = 'user' and coalesce($2->>'id', '') <> '' then 'person:' || public.dispatch_canonical_login($2->>'id')
			when $2->>'kind' = 'session' and coalesce($2->>'id', '') <> '' then 'session:' || ($2->>'id')
			when coalesce($2->>'owner', '') <> '' then 'person:' || public.dispatch_canonical_login($2->>'owner') end, nullif($3, '')], null)) as parties) scope
$$;

-- dispatch_message_row_visible is the rule of a message: one on an issue by the issue, one on no
-- issue by its conversation. messages' own policy and every policy of a row that belongs to a
-- message (dispatch_message_id_visible) ask this one function.
create function public.dispatch_message_row_visible(message_id uuid, issue_key text, message_author jsonb, message_target text, message_in_reply_to uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce(case when $2 is not null then public.dispatch_issue_visible($2)
		else public.dispatch_message_visible($1, $3, $4, $5) end, false)
$$;

create function public.dispatch_message_id_visible(message_id uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select exists (
		select 1 from public.messages seen
		where seen.id = $1 and public.dispatch_message_row_visible(seen.id, seen.issue_key, seen.author, seen.target, seen.in_reply_to))
$$;

-- dispatch_ref_visible is the rule of a reference: both ends, each judged by the rule of the row
-- it names, a component by the project its address names and a block of a comment, an ask or a
-- message by the item that owns it, as dispatch_node_visible and dispatch_embedding_visible judge
-- them (a kind that holds no project passes an open viewer).
create function public.dispatch_ref_visible(p_from_kind text, p_from_id text, p_to_kind text, p_to_id text) returns boolean
language plpgsql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
declare
	from_ok boolean;
	to_ok boolean;
begin
	from_ok := case p_from_kind
		when 'comment' then public.dispatch_comment_visible(public.dispatch_uuid_of(p_from_id))
		when 'ask' then public.dispatch_ask_visible(public.dispatch_uuid_of(p_from_id))
		when 'message' then public.dispatch_message_id_visible(public.dispatch_uuid_of(p_from_id))
		when 'artifact' then public.dispatch_artifact_visible(public.dispatch_uuid_of(p_from_id))
		else public.dispatch_viewer_open() end;
	if not coalesce(from_ok, false) then
		return false;
	end if;
	to_ok := case p_to_kind
		when 'issue' then public.dispatch_issue_visible(p_to_id)
		when 'artifact' then exists (
			select 1 from public.artifacts seen
			where seen.ref_key = p_to_id and public.dispatch_artifact_row_visible(seen.issue_key, seen.project_key, seen.session_id))
		when 'ask' then public.dispatch_ask_visible(public.dispatch_uuid_of(p_to_id))
		when 'comment' then public.dispatch_comment_visible(public.dispatch_uuid_of(p_to_id))
		when 'message' then public.dispatch_message_id_visible(public.dispatch_uuid_of(p_to_id))
		when 'block' then exists (
			select 1 from public.document_blocks seen
			where seen.node_id = p_to_id and public.dispatch_artifact_visible(seen.artifact_id))
		when 'component' then public.dispatch_sees_project(split_part(p_to_id, '/', 1))
		when 'comment_block' then public.dispatch_comment_visible(public.dispatch_uuid_of(split_part(split_part(p_to_id, '#', 1), '/', 2)))
		when 'ask_block' then public.dispatch_ask_visible(public.dispatch_uuid_of(split_part(split_part(p_to_id, '#', 1), '/', 2)))
		when 'message_block' then public.dispatch_message_id_visible(public.dispatch_uuid_of(split_part(split_part(p_to_id, '#', 1), '/', 2)))
		else public.dispatch_viewer_open() end;
	return coalesce(to_ok, false);
end;
$$;

-- dispatch_embedding_visible is the rule of an embedding: one with a project by the project rule,
-- one with none by the rule of the row it embeds, found by its kind and id.
create function public.dispatch_embedding_visible(p_project_key text, p_kind text, p_id text) returns boolean
language plpgsql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
begin
	if p_project_key is not null then
		return public.dispatch_sees_project(p_project_key);
	end if;
	return coalesce(case p_kind
		when 'issue' then public.dispatch_issue_visible(p_id)
		when 'document' then public.dispatch_artifact_visible(public.dispatch_uuid_of(p_id))
		when 'comment' then public.dispatch_comment_visible(public.dispatch_uuid_of(p_id))
		when 'ask' then public.dispatch_ask_visible(public.dispatch_uuid_of(p_id))
		when 'message' then public.dispatch_message_id_visible(public.dispatch_uuid_of(p_id))
		when 'document_block' then public.dispatch_artifact_visible(public.dispatch_uuid_of(split_part(p_id, '#', 1)))
		when 'comment_block' then public.dispatch_comment_visible(public.dispatch_uuid_of(split_part(split_part(p_id, '#', 1), '/', 2)))
		when 'message_block' then public.dispatch_message_id_visible(public.dispatch_uuid_of(split_part(split_part(p_id, '#', 1), '/', 2)))
		when 'ask_part' then public.dispatch_ask_visible(public.dispatch_uuid_of(split_part(split_part(p_id, '#', 1), '/', 2)))
		else false end, false);
end;
$$;

-- dispatch_embedding_window_visible is the rule of an embedding window's state: the rule of the
-- row its owner key names, by the window's kind.
create function public.dispatch_embedding_window_visible(p_kind text, p_owner_key text) returns boolean
language plpgsql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
begin
	return coalesce(case p_kind
		when 'document_block' then public.dispatch_artifact_visible(public.dispatch_uuid_of(p_owner_key))
		when 'comment_block' then public.dispatch_comment_visible(public.dispatch_uuid_of(split_part(p_owner_key, '/', 2)))
		when 'message_block' then public.dispatch_message_id_visible(public.dispatch_uuid_of(split_part(p_owner_key, '/', 2)))
		when 'ask_part' then public.dispatch_ask_visible(public.dispatch_uuid_of(split_part(p_owner_key, '/', 2)))
		else false end, false);
end;
$$;

create or replace function public.session_clause_visible(session_id text, viewer jsonb, filled boolean) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
    select coalesce(case
        when coalesce(($2->>'all')::boolean, false) or $1 = $2->>'session' then true
        when coalesce(($2->>'open')::boolean, false) then case
            when not coalesce(($2->>'private')::boolean, false) then true
            when not $3 then false
            when exists (
                select 1 from public.session_projects unseen
                where unseen.session_id = $1 and not (($2->'sees') ? unseen.project_key)
                offset 0
            ) then false
            when exists (
                select 1 from public.session_projects acted where acted.session_id = $1
                offset 0
            ) then true
            else coalesce((
                select listener.projects from public.route_roster_session_projects listener where listener.id = true
            )->$1 <@ ($2->'sees'), false)
        end
        when coalesce(($2->>'private')::boolean, false) and not $3 then false
        when exists (
            select 1 from public.session_projects acted
            where acted.session_id = $1 and ($2->'sees') ? acted.project_key
            offset 0
        ) then
            not coalesce(($2->>'private')::boolean, false) or not exists (
                select 1 from public.session_projects unseen
                join public.projects hidden on hidden.key = unseen.project_key and hidden.visibility = 'private'
                where unseen.session_id = $1 and not (($2->'sees') ? unseen.project_key)
                offset 0
            )
        when coalesce(($2->>'private')::boolean, false) and not exists (
            select 1 from public.session_projects acted where acted.session_id = $1
            offset 0
        ) then
            coalesce((
                select record.listed <> '[]'::jsonb and record.listed <@ ($2->'sees')
                from (
                    select listener.projects->$1 as listed
                    from public.route_roster_session_projects listener where listener.id = true
                ) record
            ), false)
        else false
    end, false)
$$;

create or replace function public.session_content_visible(session_id text, viewer jsonb) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
select coalesce(not exists (
				select 1 from public.session_projects unseen
				where unseen.session_id = $1 and not (($2->'sees') ? unseen.project_key)
				offset 0)
			and not exists (
				select 1 from public.session_reached_projects reached
				where reached.session_id = $1 and not (($2->'sees') ? reached.project_key)
				offset 0)
			and case when coalesce((select listener.projects from public.route_roster_session_projects listener join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now()) ? $1, false) then
				((select listener.projects from public.route_roster_session_projects listener join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now())->$1) <@ ($2->'sees')
				and ((coalesce(($2::jsonb->>'open')::boolean, false)
						and exists (select 1 from public.session_projects_filled offset 0)
						and (jsonb_array_length((select listener.projects from public.route_roster_session_projects listener join public.route_roster roster on roster.id = listener.id where listener.id = true and roster.expires_at > now())->$1) > 0
							or exists (select 1 from public.session_projects acted where acted.session_id = $1 offset 0)))
					or (not coalesce(($2::jsonb->>'open')::boolean, false) and (exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login = $2::jsonb->>'person'
				offset 0)
			and not exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login is distinct from $2::jsonb->>'person'
				offset 0))))
			else
				(coalesce(($2::jsonb->>'open')::boolean, false)
					and exists (select 1 from public.session_projects_filled offset 0)
					and exists (select 1 from public.session_owners tied where tied.session_id = $1 offset 0)
					and not exists (
						select 1 from public.session_owners tied
						join public.projects hidden on hidden.visibility = 'private' and not (($2->'sees') ? hidden.key)
						left join public.people tied_person on tied_person.email = tied.login
						where tied.session_id = $1 and /* project access: PersonSeesProjectSQL */ (hidden.owner = tied.login
		or exists (
			select 1 from public.project_access listed
			where listed.project_key = hidden.key and listed.principal_kind = 'person' and listed.principal = tied.login
			offset 0)
		or exists (
			select 1
			from public.project_access listed
			join public.access_group_members member on member.group_name = listed.principal
			where listed.project_key = hidden.key and listed.principal_kind = 'group' and member.person = tied.login
			offset 0)
		or (hidden.visibility = 'public' and tied_person.member_kind = 'full'))
						offset 0))
				or (not coalesce(($2::jsonb->>'open')::boolean, false) and (exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login = $2::jsonb->>'person'
				offset 0)
			and not exists (
				select 1 from public.session_owners tied
				where tied.session_id = $1 and tied.login is distinct from $2::jsonb->>'person'
				offset 0)) and not exists (
				select 1 from public.projects seen
				left join public.people viewer_person on viewer_person.email = $2::jsonb->>'person'
				where not (($2->'sees') ? seen.key) and /* project access: PersonSeesProjectSQL */ (seen.owner = $2::jsonb->>'person'
		or exists (
			select 1 from public.project_access listed
			where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = $2::jsonb->>'person'
			offset 0)
		or exists (
			select 1
			from public.project_access listed
			join public.access_group_members member on member.group_name = listed.principal
			where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = $2::jsonb->>'person'
			offset 0)
		or (seen.visibility = 'public' and viewer_person.member_kind = 'full'))
				offset 0))
			end, false)
$$;

create or replace function public.record_project_made_private() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
	insert into public.session_reached_projects (session_id, project_key)
	select distinct held.session, new.key
	from public.route_roster_session_projects listener
	cross join lateral jsonb_each(listener.projects) as held (session, projects)
	where listener.id = true and held.session <> ''
		and jsonb_typeof(held.projects) = 'array' and held.projects ? new.key
		and not exists (
			select 1 from public.session_reached_projects recorded
			where recorded.session_id = held.session and recorded.project_key = new.key);
	return null;
end
$$;

create or replace function public.sync_route_roster_session_projects() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
    insert into public.route_roster_session_projects (id, projects)
    values (new.id, coalesce((
        select jsonb_object_agg(listed->>'session_id', listed->'projects')
        from jsonb_array_elements(new.sessions) listed
        where listed->>'session_id' is not null and jsonb_typeof(listed->'projects') = 'array'
    ), '{}'::jsonb))
    on conflict (id) do update set projects = excluded.projects;

    insert into public.session_reached_projects (session_id, project_key)
    select distinct listed->>'session_id', named.key
    from jsonb_array_elements(new.sessions) listed
    cross join lateral jsonb_array_elements_text(
        case when jsonb_typeof(listed->'projects') = 'array' then listed->'projects' else '[]'::jsonb end
    ) as listed_project (key)
    join public.projects named on named.key = listed_project.key and named.visibility = 'private'
    where coalesce(listed->>'session_id', '') <> ''
        and not exists (
            select 1 from public.session_reached_projects recorded
            where recorded.session_id = listed->>'session_id' and recorded.project_key = named.key);
    return new;
end
$$;

create or replace function public.projects_session_projects_swept() returns trigger
language plpgsql security definer set search_path = pg_catalog, public
as $$
begin
  delete from public.session_projects where project_key = old.key;
  return old;
end $$;

create or replace function public.user_threads_record(
  p_thread uuid, p_kind text, p_author_kind text, p_author_id text, p_at timestamptz,
  p_write uuid, p_reply boolean, p_issue text, p_artifact uuid
) returns void
language plpgsql security definer set search_path = pg_catalog, public
as $$
declare
  v_writer text := case when p_author_kind = 'user' then public.user_threads_login(p_author_id) end;
  v_project text;
begin
  if p_issue is not null then
    select project_key into v_project from public.issues where key = p_issue;
  elsif p_artifact is not null then
    select project_key into v_project from public.artifacts where id = p_artifact;
  end if;
  if v_project is null then
    return;
  end if;
  if p_reply then
    update public.user_threads
    set replied_at = greatest(replied_at, p_at),
        last_reply_id = case when replied_at is null or p_at >= replied_at then p_write else last_reply_id end,
        dismissed_at = null,
        version = version + 1
    where thread_id = p_thread and login is distinct from v_writer;
  end if;
  if v_writer is not null then
    insert into public.user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through)
    values (v_writer, p_thread, p_kind, v_project, p_issue,
            case when p_issue is null then p_artifact end, p_at)
    on conflict (login, thread_id) do update
      set read_through = greatest(user_threads.read_through, excluded.read_through);
  end if;
end;
$$;
