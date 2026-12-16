-- 20261216193502_row_security_rules.up.sql — every rule function row security calls that main lacks, with its body, and the wrappers every policy calls, each admitting every row.
--
-- Row security on Dispatch's tables (the migrations after this one, one per table) decides each
-- row a request reads or writes by the viewer that the request pool's settings statement sends at
-- the start of each viewer transaction: dispatch.viewer_sees (the projects the viewer sees,
-- comma-joined), dispatch.viewer_person, dispatch.viewer_open, dispatch.viewer_session,
-- dispatch.viewer_private and dispatch.viewer_credential (the request's caller as {"kind", "id",
-- "owner", "service"}, the four fields model.Actor.SameCredential compares), under role
-- dispatch_app. This migration makes the functions those policies call: the rule functions, and
-- the wrappers.
--
-- The rule functions are those of cybermonklabs/legion#6138 (at 489e39fe) that main does not hold,
-- each with the body #6138 last gives it in a migration that reads only tables and columns main
-- holds (plan v192, "The rule functions and the slice whose policy first calls each"), and with the
-- language, volatility, cost, parallel marking, security definer and search_path #6138 gives it.
-- Most bodies are those of #6138's 20261128165628_row_security_functions. The id-keyed lookups are
-- those of its 20261203163628_row_security_keyed_lookups, which runs each rule only on the row its
-- key finds, rather than on every row of a sequential scan. dispatch_caller_reads_every_row is its
-- 20261129015910_search_candidates', dispatch_pull_request_visible its
-- 20261201042846_row_security_commit_pull_reads', the four search-record rules its
-- 20261202081226_row_security_project_controllers' (search_records and search_opened_hits are
-- tables main holds, 20261130120654), and dispatch_node_visible its
-- 20261207104632_graph_edges_store_class_under_row_security'. #6138's
-- 20261208173638_message_source_rules gives dispatch_node_visible, dispatch_event_row_visible and
-- dispatch_message_row_visible later bodies, which call dispatch_message_source_visible, which
-- reads messages.source_project, a column main lacks; each of the three takes its body before that
-- migration, and slice 6 brings the column, that function and the three later bodies. Each
-- function is made with create function, not create or replace, as main holds none of them, so a
-- function of the same name and arguments refuses the migration rather than being replaced.
--
-- The readers of the settings (dispatch_viewer_sees, dispatch_viewer_open, dispatch_viewer_person,
-- dispatch_viewer_session, dispatch_viewer_private, dispatch_viewer_credential) each read one
-- setting with nullif(current_setting(name, true), '') and fail closed where it is unset or '' (a
-- connection reused after a viewer's transaction reads ''): no project seen, not open, no person,
-- no session, a deployment read as one that holds a private project, which takes no fast path, and
-- no caller. dispatch_request_role says whether the statement runs as dispatch_app, and
-- dispatch_viewer is the viewer in the shape the access clauses read ({"person", "session", "open",
-- "sees", "private"}, with "all" false). dispatch_canonical_login is model.CanonicalLogin's rule,
-- dispatch_uuid_of the uuid a text holds, dispatch_caller_reads_every_row the first two arms of
-- every policy for an owner-run function that applies them itself, and
-- dispatch_search_record_maker_is_viewer and dispatch_search_record_made_by_viewer the match of a
-- search record's caller with the viewer. These thirteen read the settings, the current role, or
-- nothing, and no table; they run as their invoker, and they keep PUBLIC's EXECUTE.
--
-- Every other rule function runs as its owner (security definer), with search_path pinned to
-- pg_catalog, public, and names every table by its schema, so a caller's search_path cannot hand
-- it another table or function, and a policy that asks it does not read the tables it reads under
-- row security: no policy expands another table's policy into its own, and none recurses.
-- dispatch_sees_project is the project rule and dispatch_repo_visible the repository rule;
-- dispatch_session_visible, dispatch_session_content_visible, dispatch_party_visible,
-- dispatch_role_visible and dispatch_broadcast_visible are access.SessionClause,
-- access.SessionContentClause, access.PartyClause, access.RoleClause and access.BroadcastClause
-- over the viewer; dispatch_node_visible and dispatch_tuple_end_visible are a graph node's rule by
-- its kind; and each of the others finds a row by its key, or takes a row's columns, and applies
-- that row's table's rule. #6138's 20261128165628 header says why each is written as it is. Each
-- is followed by a revoke of EXECUTE from PUBLIC and a grant of it to dispatch_app
-- (20261216193500_dispatch_app_role makes the role), so no role but the owner and dispatch_app runs
-- a function that reads past every policy (store.TestNoOwnerRunFunctionIsOpenToTheReadLogin).
--
-- main's own functions are not changed: session_clause_visible, session_content_visible,
-- record_project_made_private, sync_route_roster_session_projects, projects_session_projects_swept
-- and user_threads_record keep their bodies and attributes, and this migration neither creates nor
-- replaces any of them. dispatch_session_visible calls session_clause_visible, and
-- dispatch_session_content_visible calls session_content_visible; main holds both as invoker
-- functions with no SET clause (20261212064519_rule_functions_standard_bodies), so, called from an
-- owner-run helper, each runs as the helper's owner and reads its tables past every policy, as the
-- helper does.
--
-- dispatch_repo_visible compares issues.repo with the lower case form of the name it is given, as
-- #6138's does. #6138 holds that column to that form with the check issues_repo_lower
-- (20261130181114, validated in 20261130181127), which main does not hold, so on main the rule
-- rests on the writers of issues.repo storing the lower case form.
--
-- The wrappers are what each table's policies call: dispatch_rule_<suffix> in its viewer policy and
-- dispatch_limited_rule_<suffix> in its limited_reader policy, one pair for each class of
-- store.RowSecurityClasses (the suffix store.RowSecurityClassLetters names) and one pair for each
-- table whose predicate differs from its class's (the suffix is the table's name), each taking the
-- columns that table's policies pass. Each is plain SQL, stable and parallel safe, neither security
-- definer nor SET, so the planner inlines it into the policy, and each keeps PUBLIC's EXECUTE, since
-- a function in a policy expression is checked for EXECUTE against the role that queries. Each body
-- is `select true` until the slice that writes its class's rule replaces it with create or replace
-- function, which writes the function's row of pg_proc and takes no lock a read or a write of a
-- table waits on, so no later slice takes a lock on a table that long reads hold, and every helper a
-- rule will call exists from this migration on (store.TestTheRuleOfEachClassIsItsSlicesBody).
--
-- This makes functions and grants EXECUTE on them. Making a function writes its row of pg_proc.
-- An SQL body is parsed then (check_function_bodies), so each function comes after every function
-- its body names, and the parse takes ACCESS SHARE on each table the body names until the
-- migration commits, which only an ACCESS EXCLUSIVE holder conflicts with. A plpgsql body is
-- checked for its syntax alone, so store.TestEveryRuleFunctionRunsOnMainsSchema calls each rule
-- function once for each arm of its body. This migration neither reads, rewrites nor refuses any
-- row. The release before this one calls none of these functions; rollback is an image rollback
-- alone, since that release runs as the tables' owner, which row security does not hold.

-- The readers of the viewer settings, the request role, and the viewer.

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
-- Unicode white space trimmed from both ends and the ASCII letters lowered, nothing else. It builds
-- each white space character it trims with chr() from its code point, so the body is ASCII.
-- user_threads_login and Postgres's lower() fold a non-ASCII letter too (U+212A KELVIN SIGN to "k")
-- and trim ASCII space alone, so each rule below that compares a stored login with the viewer's
-- person or the viewer's caller puts it through this one function. It is SQL, immutable, neither
-- security definer nor SET, so the statement that calls it inlines it, and the planner folds the
-- chr() calls, all immutable, to one constant.
create function public.dispatch_canonical_login(login text) returns text
language sql immutable parallel safe
as $$select translate(btrim($1, chr(9) || chr(10) || chr(11) || chr(12) || chr(13) || chr(32) || chr(133) || chr(160) || chr(5760) || chr(8192) || chr(8193) || chr(8194) || chr(8195) || chr(8196) || chr(8197) || chr(8198) || chr(8199) || chr(8200) || chr(8201) || chr(8202) || chr(8232) || chr(8233) || chr(8239) || chr(8287) || chr(12288)), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')$$;

-- dispatch_uuid_of is the uuid a text holds, null for a text that is no uuid, so a rule that looks
-- a row up by a key held in text never casts a key that is not one.
create function public.dispatch_uuid_of(value text) returns uuid
language sql immutable parallel safe
as $$
	select case when $1 ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then $1::uuid end
$$;

-- dispatch_caller_reads_every_row is the first two arms of every policy, as an owner-run function
-- that reads past row security applies them itself: its caller is not the request role, or the
-- viewer is open while no project is private (the fast path). A definer runs as its owner, whose
-- current_user is not dispatch_app, so this reads the role its caller runs as from the role setting
-- (current_setting('role')), which set role writes and a definer leaves as it is. It is SQL,
-- stable, neither security definer nor SET, so the function that calls it inlines it.
create function public.dispatch_caller_reads_every_row() returns boolean
language sql stable parallel safe
as $$
	select current_setting('role', true) is distinct from 'dispatch_app'
		or (public.dispatch_viewer_open() and not public.dispatch_viewer_private())
$$;

-- The project rule.
--
-- dispatch_sees_project is the last arm of the project rule in every policy that asks it, after
-- the fast path (dispatch_viewer_open and not dispatch_viewer_private) and the viewer's own list
-- (dispatch_viewer_sees): the viewer sees the project, or the viewer is open and the project is
-- public. It probes projects by its primary key as its owner, so no policy reads projects under row
-- security. At the default cost of a SQL function, 100 operators, a generic plan probes an index
-- for each row it walks rather than hash the table once (the priorities read with a project named,
-- api.TestThePrioritiesReadKeepsItsPlansWithAProjectNamed), so it is declared at the cost of the
-- rule functions a policy calls (session_clause_visible, session_content_visible), which keeps the
-- plans of the request role the owner's.
create function public.dispatch_sees_project(project text) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce($1 = any(public.dispatch_viewer_sees())
		or (public.dispatch_viewer_open() and exists (
			select 1 from public.projects seen
			where seen.key = $1 and seen.visibility = 'public')), false)
$$;
revoke execute on function public.dispatch_sees_project(text) from public;
grant execute on function public.dispatch_sees_project(text) to dispatch_app;

-- dispatch_going_request_visible: every non-empty going_requests.project passes the project rule,
-- whether or not a project holds that key. Only project = '' (a question about every project)
-- passes by its own author, by the test api's goingRunIsTheCallers applies to a run's reader: the
-- author names a credential (graphstore.NamesCredential) and is the same credential as the
-- viewer's caller, as model.Actor.SameCredential compares them, each login in its canonical form
-- (dispatch_canonical_login). A viewer with no caller set matches no author.
create function public.dispatch_going_request_visible(project text, author jsonb) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce(case
		when $1 <> '' then public.dispatch_sees_project($1)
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
revoke execute on function public.dispatch_going_request_visible(text, jsonb) from public;
grant execute on function public.dispatch_going_request_visible(text, jsonb) to dispatch_app;

create function public.dispatch_going_request_id_visible(request_id uuid) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_going_request_visible(seen.project, seen.author)
		from public.going_requests seen
		where seen.id = $1), false)
$$;
revoke execute on function public.dispatch_going_request_id_visible(uuid) from public;
grant execute on function public.dispatch_going_request_id_visible(uuid) to dispatch_app;

-- The repository rule.
--
-- dispatch_repo_visible is the repository rule: an open viewer of a deployment with no private
-- project reads every repository; otherwise a viewer reads a repository an issue of a project it
-- sees resolves to (an issue's own repository, an ancestor's, or its project's default repository
-- where an issue names none), and an open viewer one that no issue of any project resolves to. It
-- compares repositories without case, as GitHub does, by the lower case form of the name it is
-- given.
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
revoke execute on function public.dispatch_repo_visible(text) from public;
grant execute on function public.dispatch_repo_visible(text) to dispatch_app;

-- The issue rule, and the rules over it.

create function public.dispatch_issue_visible(issue_key text) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_sees_project(seen.project_key)
		from public.issues seen
		where seen.key = $1), false)
$$;
revoke execute on function public.dispatch_issue_visible(text) from public;
grant execute on function public.dispatch_issue_visible(text) to dispatch_app;

-- dispatch_issue_or_repo_visible is the rule of a pull request: one with an issue by the issue,
-- one with none by its repository (dispatch_repo_visible). It is parallel safe as the two rules it
-- asks are, so a statement over a table whose policy asks it keeps the parallel plans its policy's
-- own arms allowed.
create function public.dispatch_issue_or_repo_visible(issue_key text, repo text) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce(case when $1 is not null then public.dispatch_issue_visible($1)
		else public.dispatch_repo_visible($2) end, false)
$$;
revoke execute on function public.dispatch_issue_or_repo_visible(text, text) from public;
grant execute on function public.dispatch_issue_or_repo_visible(text, text) to dispatch_app;

create function public.dispatch_check_result_visible(result_id uuid) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_issue_visible(seen.issue_key)
		from public.check_results seen
		where seen.id = $1), false)
$$;
revoke execute on function public.dispatch_check_result_visible(uuid) from public;
grant execute on function public.dispatch_check_result_visible(uuid) to dispatch_app;

-- The session, party and role rules.
--
-- Each policy tests the fast path (not dispatch_request_role(), and dispatch_viewer_open() and
-- not dispatch_viewer_private()) before it calls one of these, so a statement of an open viewer in
-- a deployment that holds no private project calls none of them for any row. Behind those arms each
-- is a function Postgres never inlines (security definer, with a pinned search_path), so a policy
-- that reads a parent table does not expand the parent's policy into the statement. Each answers by
-- the clauses of the access package it names, and is declared at the cost the other rule functions
-- a policy calls are, so a generic plan reads the table as the owner's does.
--
-- dispatch_session_visible is access.SessionClause over the viewer, and
-- dispatch_session_content_visible access.SessionContentClause, the second rule a session party of
-- a conversation is held to; each calls main's session_clause_visible or session_content_visible.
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
revoke execute on function public.dispatch_session_visible(text) from public;
grant execute on function public.dispatch_session_visible(text) to dispatch_app;

create function public.dispatch_session_content_visible(session_id text) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select /* project access: SessionContentClause */ coalesce((coalesce((viewer.v::jsonb->>'all')::boolean, false) or ($1) = viewer.v::jsonb->>'session'
		or (coalesce((viewer.v::jsonb->>'open')::boolean, false) and not coalesce((viewer.v::jsonb->>'private')::boolean, false))
		or public.session_content_visible(($1), viewer.v::jsonb)), false)
	from (select public.dispatch_viewer() as v) viewer
$$;
revoke execute on function public.dispatch_session_content_visible(text) from public;
grant execute on function public.dispatch_session_content_visible(text) to dispatch_app;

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
revoke execute on function public.dispatch_party_visible(text[]) from public;
grant execute on function public.dispatch_party_visible(text[]) to dispatch_app;

-- dispatch_role_visible is access.RoleClause over the viewer for the role named role_name, which
-- reads the role's held_by tuples as the owner.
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
revoke execute on function public.dispatch_role_visible(text) from public;
grant execute on function public.dispatch_role_visible(text) to dispatch_app;

-- The document rules, and the rules of the rows that belong to an issue or a document.

create function public.dispatch_artifact_row_visible(issue_key text, project_key text, session_id text) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce(case
		when $1 is not null then public.dispatch_issue_visible($1)
		when $2 is not null then public.dispatch_sees_project($2)
		else public.dispatch_party_visible(array['session:' || $3])
	end, false)
$$;
revoke execute on function public.dispatch_artifact_row_visible(text, text, text) from public;
grant execute on function public.dispatch_artifact_row_visible(text, text, text) to dispatch_app;

create function public.dispatch_artifact_visible(artifact_id uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_artifact_row_visible(seen.issue_key, seen.project_key, seen.session_id)
		from public.artifacts seen
		where seen.id = $1), false)
$$;
revoke execute on function public.dispatch_artifact_visible(uuid) from public;
grant execute on function public.dispatch_artifact_visible(uuid) to dispatch_app;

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
revoke execute on function public.dispatch_issue_or_document_visible(text, uuid) from public;
grant execute on function public.dispatch_issue_or_document_visible(text, uuid) to dispatch_app;

create function public.dispatch_comment_visible(comment_id uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_issue_or_document_visible(seen.issue_key, seen.artifact_id)
		from public.comments seen
		where seen.id = $1), false)
$$;
revoke execute on function public.dispatch_comment_visible(uuid) from public;
grant execute on function public.dispatch_comment_visible(uuid) to dispatch_app;

create function public.dispatch_ask_visible(ask_id uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_issue_or_document_visible(seen.issue_key, seen.artifact_id)
		from public.asks seen
		where seen.id = $1), false)
$$;
revoke execute on function public.dispatch_ask_visible(uuid) from public;
grant execute on function public.dispatch_ask_visible(uuid) to dispatch_app;

-- The event rules. dispatch_event_row_visible is the body of #6138's 20261128165628; its
-- 20261208173638 body, which also asks dispatch_message_source_visible, is slice 6's.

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
revoke execute on function public.dispatch_event_row_visible(text, text, uuid, text, jsonb) from public;
grant execute on function public.dispatch_event_row_visible(text, text, uuid, text, jsonb) to dispatch_app;

create function public.dispatch_event_visible(event_id bigint) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_event_row_visible(seen.project_key, seen.issue_key, seen.artifact_id, seen.type, seen.payload)
		from public.events seen
		where seen.id = $1), false)
$$;
revoke execute on function public.dispatch_event_visible(bigint) from public;
grant execute on function public.dispatch_event_visible(bigint) to dispatch_app;

-- The priority rule.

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
revoke execute on function public.dispatch_priority_tuple_visible(text, text, text, text) from public;
grant execute on function public.dispatch_priority_tuple_visible(text, text, text, text) to dispatch_app;

-- The message and broadcast rules.
--
-- dispatch_message_visible judges a message on no issue by its conversation's parties
-- (access.PartyClause): its node's, read as the owner, else those graphstore.ThreadParties gives it
-- from its thread root's author and target (read up in_reply_to as the owner), or its own where it
-- answers nothing, so a message whose node is not written yet passes its writer and the viewers its
-- parties admit, and no other.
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
revoke execute on function public.dispatch_message_visible(uuid, jsonb, text, uuid) from public;
grant execute on function public.dispatch_message_visible(uuid, jsonb, text, uuid) to dispatch_app;

-- dispatch_message_row_visible is the rule of a message: one on an issue by the issue, one on no
-- issue by its conversation. messages' own policy and every policy of a row that belongs to a
-- message (dispatch_message_id_visible) ask this one function. It is the body of #6138's
-- 20261128165628; its 20261208173638 body, which also asks dispatch_message_source_visible, is
-- slice 6's.
create function public.dispatch_message_row_visible(message_id uuid, issue_key text, message_author jsonb, message_target text, message_in_reply_to uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce(case when $2 is not null then public.dispatch_issue_visible($2)
		else public.dispatch_message_visible($1, $3, $4, $5) end, false)
$$;
revoke execute on function public.dispatch_message_row_visible(uuid, text, jsonb, text, uuid) from public;
grant execute on function public.dispatch_message_row_visible(uuid, text, jsonb, text, uuid) to dispatch_app;

create function public.dispatch_message_id_visible(message_id uuid) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_message_row_visible(seen.id, seen.issue_key, seen.author, seen.target, seen.in_reply_to)
		from public.messages seen
		where seen.id = $1), false)
$$;
revoke execute on function public.dispatch_message_id_visible(uuid) from public;
grant execute on function public.dispatch_message_id_visible(uuid) to dispatch_app;

-- dispatch_broadcast_visible is access.BroadcastClause, which reads the broadcast and every copy
-- of it as the owner; a broadcast its own insert writes, which no row holds yet and no copy
-- follows, passes an open viewer and its sender, as the clause would once it is stored. It folds
-- the author's login (dispatch_canonical_login) before it compares it with the viewer's person.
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
revoke execute on function public.dispatch_broadcast_visible(uuid, jsonb) from public;
grant execute on function public.dispatch_broadcast_visible(uuid, jsonb) to dispatch_app;

-- The graph rules.
--
-- dispatch_node_visible is a graph node's rule by its kind: an issue, a document, an ask, a
-- comment, a message or a document's block by its project (the project rule), else its parties
-- (access.PartyClause), else no viewer; a recorded result by both its own issue and its check's
-- issue; an ask's, a comment's or a message's block by its item's node; a component by the project
-- its address names; a person, a session and a role by access.PersonClause, access.SessionClause
-- and access.RoleClause over the node's id; a page by its session's or its role's rule; the
-- schema's own nodes (supertag, attribute, lens_kind) to every viewer that is set; a lens and a
-- risk by their project, else their parties; a constraint by its project, else its parties, else
-- every viewer that is set; an interaction by its project, else every viewer that is set; and a
-- kind it does not know to no viewer. It is the body of #6138's 20261207104632, the last before
-- its 20261208173638, whose body also asks dispatch_message_source_visible and is slice 6's.
-- dispatch_tuple_end_visible is that rule over the node an end of a tuple names, read as the
-- owner. Both are declared at a high cost and test the fast path first, and both are plpgsql,
-- which runs the statement of the one kind a call names.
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
	when 'result' then
		return coalesce((
			select public.dispatch_issue_visible(seen.issue_key) and public.dispatch_issue_visible(seen.check_issue_keyz)
			from public.check_results seen
			where seen.id = public.dispatch_uuid_of(node_id)), false);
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
	when 'supertag', 'attribute', 'lens_kind' then
		return coalesce(public.dispatch_viewer_open() or public.dispatch_viewer_person() is not null
			or public.dispatch_viewer_session() is not null or coalesce(cardinality(public.dispatch_viewer_sees()), 0) > 0, false);
	when 'lens', 'risk', 'constraint', 'interaction' then
		return coalesce(case when node_project is not null then public.dispatch_sees_project(node_project)
			when node_parties is not null and node_kind <> 'interaction' then public.dispatch_party_visible(node_parties)
			when node_kind in ('constraint', 'interaction') then public.dispatch_viewer_open() or public.dispatch_viewer_person() is not null
				or public.dispatch_viewer_session() is not null or coalesce(cardinality(public.dispatch_viewer_sees()), 0) > 0
			else false end, false);
	else
		return false;
	end case;
end;
$$;
revoke execute on function public.dispatch_node_visible(text, text, text, text[]) from public;
grant execute on function public.dispatch_node_visible(text, text, text, text[]) to dispatch_app;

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
revoke execute on function public.dispatch_tuple_end_visible(text, text) from public;
grant execute on function public.dispatch_tuple_end_visible(text, text) to dispatch_app;

-- dispatch_ref_visible is the rule of a reference: both ends, each judged by the rule of the row
-- it names, a component by the project its address names, a block of a comment, an ask or a
-- message by the item that owns it, and a recorded result by the rule of a graph tuple's end
-- (dispatch_node_visible), as dispatch_node_visible and dispatch_embedding_visible judge them (a
-- kind that holds no project passes an open viewer).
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
		when 'artifact' then coalesce((
			select public.dispatch_artifact_row_visible(seen.issue_key, seen.project_key, seen.session_id)
			from public.artifacts seen
			where seen.ref_key = p_to_id), false)
		when 'ask' then public.dispatch_ask_visible(public.dispatch_uuid_of(p_to_id))
		when 'comment' then public.dispatch_comment_visible(public.dispatch_uuid_of(p_to_id))
		when 'message' then public.dispatch_message_id_visible(public.dispatch_uuid_of(p_to_id))
		when 'block' then exists (
			select 1 from (
				select seen.artifact_id from public.document_blocks seen
				where seen.node_id = p_to_id offset 0) k
			where public.dispatch_artifact_visible(k.artifact_id))
		when 'component' then public.dispatch_sees_project(split_part(p_to_id, '/', 1))
		when 'comment_block' then public.dispatch_comment_visible(public.dispatch_uuid_of(split_part(split_part(p_to_id, '#', 1), '/', 2)))
		when 'ask_block' then public.dispatch_ask_visible(public.dispatch_uuid_of(split_part(split_part(p_to_id, '#', 1), '/', 2)))
		when 'message_block' then public.dispatch_message_id_visible(public.dispatch_uuid_of(split_part(split_part(p_to_id, '#', 1), '/', 2)))
		when 'result' then public.dispatch_node_visible('result', p_to_id, null, null)
		else public.dispatch_viewer_open() end;
	return coalesce(to_ok, false);
end;
$$;
revoke execute on function public.dispatch_ref_visible(text, text, text, text) from public;
grant execute on function public.dispatch_ref_visible(text, text, text, text) to dispatch_app;

-- The workflow rules.
--
-- dispatch_workflow_node_visible judges a workflow node by the issue it is part of, its issue
-- attribute or else its part_of tuple, read as the owner, through the project rule, and a node
-- that names no issue passes only the viewer whose session or person made it.
create function public.dispatch_workflow_node_visible(node_kind text, node_id text, node_attributes jsonb, node_made_by jsonb) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((public.dispatch_viewer_open() and not public.dispatch_viewer_private()) or case
		when node.issue is not null then coalesce((
			select public.dispatch_sees_project(part_of.project_key)
			from public.issues part_of
			where part_of.key = node.issue), false)
		else ($4->>'kind' = 'session' and $4->>'id' = public.dispatch_viewer_session())
			or ($4->>'kind' = 'user' and public.dispatch_canonical_login($4->>'id') = public.dispatch_viewer_person())
			or public.dispatch_canonical_login($4->>'owner') = public.dispatch_viewer_person() end, false)
	from (select coalesce($3->>'issue', (
		select part_of.to_id from public.workflow_tuples part_of
		where part_of.from_kind = $1 and part_of.from_id = $2 and part_of.kind = 'part_of' and part_of.to_kind = 'issue'
		order by part_of.seq desc limit 1)) as issue) node
$$;
revoke execute on function public.dispatch_workflow_node_visible(text, text, jsonb, jsonb) from public;
grant execute on function public.dispatch_workflow_node_visible(text, text, jsonb, jsonb) to dispatch_app;

create function public.dispatch_workflow_tuple_visible(from_kind text, from_id text) returns boolean
language sql stable cost 0.0001 security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_workflow_node_visible(seen.kind, seen.id, seen.attributes, seen.made_by)
		from public.workflow_nodes seen
		where seen.kind = $1 and seen.id = $2), false)
$$;
revoke execute on function public.dispatch_workflow_tuple_visible(text, text) from public;
grant execute on function public.dispatch_workflow_tuple_visible(text, text) to dispatch_app;

-- The embedding rules.
--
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
revoke execute on function public.dispatch_embedding_visible(text, text, text) from public;
grant execute on function public.dispatch_embedding_visible(text, text, text) to dispatch_app;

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
revoke execute on function public.dispatch_embedding_window_visible(text, text) from public;
grant execute on function public.dispatch_embedding_window_visible(text, text) to dispatch_app;

-- The pull request rule.
--
-- dispatch_pull_request_visible(repo, number) is the rule of a pull request for a row that holds
-- no issue column of its own (pull_request_texts, pull_request_reads_owed). Where
-- pull_request_heads stores the pull request, it answers the rule that row's own policy applies
-- (dispatch_issue_or_repo_visible: its issue where it names one, else its repository); where it
-- stores none, the repository rule.
create function public.dispatch_pull_request_visible(repo text, number integer) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce(
		(select public.dispatch_issue_or_repo_visible(head.issue_key, head.repo)
			from public.pull_request_heads head where head.repo = $1 and head.number = $2),
		public.dispatch_repo_visible($1))
$$;
revoke execute on function public.dispatch_pull_request_visible(text, integer) from public;
grant execute on function public.dispatch_pull_request_visible(text, integer) to dispatch_app;

-- The search-record rules.
--
-- A search record (search_records, 20261130120654) is visible only to the viewer who made it, and
-- only within the projects that viewer still sees. dispatch_search_record_maker_is_viewer, the
-- strict match, is the viewer who made it: a session's search by the viewer's session, and a
-- person's (accesslog.KindUser), a personal token's (KindToken, by its owner) and a broker token's
-- that names a person (KindBrokerToken) by the viewer's person, each login in its canonical form.
-- dispatch_search_record_made_by_viewer, the wide match, is the strict match or a caller that
-- names no person and no session, whose record is held to its projects alone. Both read the
-- viewer's settings alone, so both run as their invoker. dispatch_search_record_visible adds the
-- projects, as api's searchRecordSeenSQL holds a reader to them, and reads projects, so it runs as
-- its owner. dispatch_search_record_id_visible reads a record by id as the owner and asks
-- dispatch_search_record_visible, so search_opened_hits' policy does not expand search_records'.
create function public.dispatch_search_record_maker_is_viewer(caller_kind text, caller_id text) returns boolean
language sql stable parallel safe
as $$
	select coalesce(case
		when $1 = 'session' then $2 = public.dispatch_viewer_session()
		when $1 in ('user', 'token') then public.dispatch_canonical_login($2) = public.dispatch_viewer_person()
		when $1 = 'broker-token' then not (starts_with($2, 'service:') or starts_with($2, 'ci-results:'))
			and public.dispatch_canonical_login($2) = public.dispatch_viewer_person()
		else false end, false)
$$;

create function public.dispatch_search_record_made_by_viewer(caller_kind text, caller_id text) returns boolean
language sql stable parallel safe
as $$
	select public.dispatch_search_record_maker_is_viewer($1, $2) or coalesce(case
		when $1 in ('session', 'user', 'token') then false
		when $1 = 'broker-token' then starts_with($2, 'service:') or starts_with($2, 'ci-results:')
		else true end, false)
$$;

create function public.dispatch_search_record_visible(filters jsonb, caller_kind text, caller_id text) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce(public.dispatch_search_record_made_by_viewer($2, $3)
		and case when $1 ? 'projects' or $1 ? 'number_project'
			then not exists (
				select 1 from (
					select kept.key from jsonb_array_elements_text(coalesce($1->'projects', '[]'::jsonb)) as kept (key)
					union all select $1->>'number_project' where $1 ? 'number_project') as named (key)
				where not (named.key = any(public.dispatch_viewer_sees())
					or (public.dispatch_viewer_open() and not exists (
						select 1 from public.projects held where held.key = named.key and held.visibility = 'private'))))
			else public.dispatch_viewer_open() or public.dispatch_search_record_maker_is_viewer($2, $3) end
		and (coalesce(($1->>'project_count')::int, 0) <= jsonb_array_length(coalesce($1->'projects', '[]'::jsonb))
			or not exists (select 1 from public.projects every_project where not public.dispatch_sees_project(every_project.key))), false)
$$;
revoke execute on function public.dispatch_search_record_visible(jsonb, text, text) from public;
grant execute on function public.dispatch_search_record_visible(jsonb, text, text) to dispatch_app;

create function public.dispatch_search_record_id_visible(search_id uuid) returns boolean
language sql stable cost 0.0001 parallel safe security definer set search_path = pg_catalog, public
as $$
	select coalesce((
		select public.dispatch_search_record_visible(seen.filters, seen.caller_kind, seen.caller_id)
		from public.search_records seen
		where seen.id = $1), false)
$$;
revoke execute on function public.dispatch_search_record_id_visible(uuid) from public;
grant execute on function public.dispatch_search_record_id_visible(uuid) to dispatch_app;

-- The class wrappers: one pair for each class of store.RowSecurityClasses, named by the suffix
-- store.RowSecurityClassLetters gives the class.

create function public.dispatch_rule_p(project text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_p(project text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_i(issue_key text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_i(issue_key text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_l(issue_key text, target_key text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_l(issue_key text, target_key text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_o(issue_key text, artifact_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_o(issue_key text, artifact_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_a(issue_key text, project_key text, session_id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_a(issue_key text, project_key text, session_id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_d(artifact_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_d(artifact_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_c(comment_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_c(comment_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_k(ask_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_k(ask_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_m(message_id uuid, issue_key text, author jsonb, target text, in_reply_to uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_m(message_id uuid, issue_key text, author jsonb, target text, in_reply_to uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_mc(message_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_mc(message_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_pb(post_kind text, post_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_pb(post_kind text, post_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_e(project_key text, issue_key text, artifact_id uuid, event_type text, payload jsonb) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_e(project_key text, issue_key text, artifact_id uuid, event_type text, payload jsonb) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_ec(event_id bigint) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_ec(event_id bigint) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_g(node_kind text, node_id text, node_project text, node_parties text[]) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_g(node_kind text, node_id text, node_project text, node_parties text[]) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_gt(from_kind text, from_id text, to_kind text, to_id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_gt(from_kind text, from_id text, to_kind text, to_id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_r(from_kind text, from_id text, to_kind text, to_id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_r(from_kind text, from_id text, to_kind text, to_id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_wf(node_kind text, node_id text, attributes jsonb, made_by jsonb) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_wf(node_kind text, node_id text, attributes jsonb, made_by jsonb) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_pr() returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_pr() returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_gr(request_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_gr(request_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_cr(result_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_cr(result_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_em(project_key text, kind text, id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_em(project_key text, kind text, id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_b(broadcast_id uuid, author jsonb) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_b(broadcast_id uuid, author jsonb) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_s(session_id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_s(session_id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_rr() returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_rr() returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_r_repo(repo text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_r_repo(repo text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_sr(filters jsonb, caller_kind text, caller_id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_sr(filters jsonb, caller_kind text, caller_id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_sh(search_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_sh(search_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_fp() returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_fp() returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_w() returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_w() returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_x() returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_x() returns boolean
language sql stable parallel safe
as $$ select true $$;

-- The per-table wrappers: one pair for each table whose predicate differs from its class's, named
-- by the table.

create function public.dispatch_rule_projects(project_key text, visibility text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_projects(project_key text, visibility text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_going_requests(project text, author jsonb) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_going_requests(project text, author jsonb) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_word_questions(project text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_word_questions(project text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_pull_request_heads(issue_key text, repo text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_pull_request_heads(issue_key text, repo text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_write_suggestions(source_ask_id uuid, source_issue_key text, source_artifact_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_write_suggestions(source_ask_id uuid, source_issue_key text, source_artifact_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_definitions(person text, ask_id uuid, artifact_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_definitions(person text, ask_id uuid, artifact_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_search_term_queue(issue_key text, artifact_id uuid, kind text, item_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_search_term_queue(issue_key text, artifact_id uuid, kind text, item_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_delivery_pull_requests(issue_key text, repo text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_delivery_pull_requests(issue_key text, repo text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_delivery_changes(repo text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_delivery_changes(repo text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_pull_request_attribution_moves(repo text, from_key text, to_key text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_pull_request_attribution_moves(repo text, from_key text, to_key text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_pull_request_link_reads(repo text, number integer) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_pull_request_link_reads(repo text, number integer) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_pull_request_reads_owed(repo text, number integer) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_pull_request_reads_owed(repo text, number integer) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_pull_request_texts(repo text, number integer) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_pull_request_texts(repo text, number integer) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_pull_request_former_heads(repo text, number integer) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_pull_request_former_heads(repo text, number integer) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_post_body_history(comment_id uuid, message_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_post_body_history(comment_id uuid, message_id uuid) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_priority_tuples(from_kind text, from_id text, to_kind text, to_id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_priority_tuples(from_kind text, from_id text, to_kind text, to_id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_workflow_tuples(from_kind text, from_id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_workflow_tuples(from_kind text, from_id text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_rule_embedding_window_states(kind text, owner_key text) returns boolean
language sql stable parallel safe
as $$ select true $$;

create function public.dispatch_limited_rule_embedding_window_states(kind text, owner_key text) returns boolean
language sql stable parallel safe
as $$ select true $$;
