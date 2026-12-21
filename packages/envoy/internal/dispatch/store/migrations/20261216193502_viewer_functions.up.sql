-- 20261216193502_viewer_functions.up.sql — the readers of the viewer settings, and the wrappers every row-security policy calls, each admitting every row.
--
-- Row security on Dispatch's tables decides each row a request reads or writes by the viewer that
-- the request pool's settings statement sends at the start of each viewer transaction, under role
-- dispatch_app. The readers here are how a policy reads that viewer. Each is plain SQL, stable and
-- parallel safe, neither security definer nor SET, reads one setting with
-- nullif(current_setting(name, true), '') or is built from readers that do, and fails closed where
-- its setting is unset or '' (a connection reused after a viewer's transaction reads ''):
--
-- - dispatch_viewer_projects() reads dispatch.viewer_sees, the projects the viewer sees,
--   comma-joined; unset, it answers '{}', no project.
-- - dispatch_viewer_open() reads dispatch.viewer_open, whether the viewer is a full member; unset,
--   false.
-- - dispatch_viewer_person() reads dispatch.viewer_person, the viewer's person; unset, null.
-- - dispatch_viewer_session() reads dispatch.viewer_session, the viewer's session; unset, null.
-- - dispatch_request_role() says whether the statement runs as dispatch_app (current_user), the
--   one role each table's viewer policy names; it reads no setting.
-- - dispatch_viewer_parties() answers the parties the viewer is, person:<login> of its person and
--   session:<id> of its session, each where it has one; with neither set, '{}'.
-- - dispatch_viewer_hidden() reads dispatch.viewer_hidden, the private projects the viewer does
--   not see, comma-joined; unset, '{}'. The policy that reads it reads it only where
--   dispatch_viewer_open() is true, which it is not when unset.
-- - dispatch_viewer_every_project() reads dispatch.viewer_every_project, whether the viewer sees
--   every project of the deployment; unset, false.
--
-- In this slice only the other_roles policies call one of them, dispatch_request_role; the flip
-- slices' policies call the others, each as (select public.<reader>()), which Postgres evaluates
-- once per statement. Each keeps PUBLIC's EXECUTE, since a function in a policy expression is
-- checked for EXECUTE against the role that queries. This migration makes no security definer
-- function.
--
-- The wrappers are what row security calls in this slice: dispatch_rule_<suffix> in each table's
-- viewer policy and dispatch_limited_rule_<suffix> in its limited_reader policy, one pair for each
-- class of store.RowSecurityClasses (the suffix store.RowSecurityClassLetters names) and one pair
-- for each table whose predicate differs from its class's (the suffix is the table's name), each
-- taking the columns that table's policies pass. The policies of the 238 tables that the one-table
-- migrations after this one cover (237 files: meaning_vectors and meaning_vectors_default share
-- one), and of each meaning_vectors partition (store/meaning_vectors_partitions.go), call them.
-- Each is plain SQL, stable and parallel safe, neither security definer nor SET, so the planner
-- inlines it, and each body is `select true`, so every policy admits every row and no answer
-- changes.
--
-- Each flip slice alters its tables' policies to the stored project_key form with alter policy,
-- one table per migration, and drops the viewer wrappers its tables no longer call. A wrapper goes
-- only with the last policy that calls it: dispatch_rule_pull_request_texts in rm1,
-- dispatch_rule_s and dispatch_rule_rr in rm2, dispatch_rule_r_repo in rm3, and every
-- dispatch_limited_rule_* in slice 11, except a limited wrapper whose every caller is a table a
-- removal slice drops (store.RowSecurityTableDrops), which goes with that table:
-- dispatch_limited_rule_pull_request_texts in rm1. dispatch_rule_w and dispatch_rule_x stay,
-- dropped by no slice, since the W and X policies do not change; only their limited wrappers go, in
-- slice 11.
-- store.TestEachTableHoldsItsSlicesPolicy holds each table to its slice's policy.
--
-- This makes functions. Making one writes its row of pg_proc and takes no table lock, since no body
-- here names a table; dispatch_viewer_parties comes after the two readers it calls, as an SQL body
-- is parsed when it is made. This migration neither reads, rewrites nor refuses any row. The
-- release before this one calls none of these functions; rollback is an image rollback alone,
-- since that release runs as the tables' owner, which row security does not hold.

-- The readers of the viewer settings, and the request role.

create function public.dispatch_viewer_projects() returns text[]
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

create function public.dispatch_request_role() returns boolean
language sql stable parallel safe
as $$
	select current_user = 'dispatch_app'
$$;

create function public.dispatch_viewer_parties() returns text[]
language sql stable parallel safe
as $$
	select array_remove(array['person:' || public.dispatch_viewer_person(), 'session:' || public.dispatch_viewer_session()], null)
$$;

create function public.dispatch_viewer_hidden() returns text[]
language sql stable parallel safe
as $$
	select coalesce(string_to_array(nullif(current_setting('dispatch.viewer_hidden', true), ''), ','), '{}'::text[])
$$;

create function public.dispatch_viewer_every_project() returns boolean
language sql stable parallel safe
as $$
	select coalesce(nullif(current_setting('dispatch.viewer_every_project', true), '')::boolean, false)
$$;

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
