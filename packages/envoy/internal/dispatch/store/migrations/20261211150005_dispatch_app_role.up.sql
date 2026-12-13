-- 20261211150005_dispatch_app_role.up.sql — the request role, dispatch_app, and its grants.
--
-- The request pool runs every statement as dispatch_app (set role), which meets the policies the
-- row-security migrations before this one made. The role is NOLOGIN (only the migrating login
-- takes it), NOBYPASSRLS and no superuser (so row security holds it), NOINHERIT, and owns nothing
-- (a table's owner bypasses row security). A role spans the cluster, so the first DO block makes it
-- only where no database of the cluster has yet: it ignores duplicate_object, and
-- unique_violation, which two databases migrating at once on one cluster meet when both make it in
-- the same moment. No down migration and no test teardown drops it.
--
-- The migrating login is granted the role with SET, so it may set role dispatch_app, and without
-- INHERIT, so it never holds the role's privileges as its own; on PostgreSQL 16 and later a login
-- with CREATEROLE holds ADMIN on a role it makes and may grant it to itself. dispatch_app reads and
-- writes every table and uses every sequence of schema public, and the default privileges grant
-- the same on every table and sequence the migrating login makes later, so a later migration's
-- table is the request role's to read and write as it is made; its row security is that
-- migration's to state. The grant is the one statement of the second DO block, which runs it as
-- written, as the migrating login and in the migration's transaction, because sqruff 0.44.0, which
-- the quality report lints each changed migration with, cannot parse a GRANT of a role WITH SET or
-- WITH INHERIT.
--
-- main's search coverage tables (search_coverage_counts, search_coverage_deltas and
-- search_coverage_filled, 20261124011834) count the items of every project, private ones
-- included, and only the release before this one reads and writes them, as the owner, while both
-- builds run. So the request role holds no privilege on them, nor on the delta
-- table's identity sequence: no request of this release can read a deployment-wide total, and no
-- counting trigger
-- writes them any more (20261128230939). store's TestRequestPoolRunsAsNoBypassRLSRoleAndFailsClosed
-- holds the refusal. search_items (20261201082431) holds searchable text of every project,
-- written on the system pool by the worker, synchronous drain and fill. Reviewed owner-run
-- BM25 candidate/count/keyed functions serve request searches without exposing text or names;
-- only keys, list/rank and the cached written_at needed for document metadata are returned.
-- The request role retains no table privilege. Nor on pull_request_closes
-- (20261202061244) or its identity sequence: it holds the close pass's attempts on the pull
-- requests of every project's issues, read and written only on the system pool by the closer
-- (prclose) and the boot's repository rename pass. Nor on the merge window evaluator's tables,
-- merge_window_verdicts (20261129143843), merge_window_passes and merge_window_post_attempts
-- (20261129191113), or the last one's identity sequence: they hold the merge-window check runs
-- posted to, the passes judged over and the posts tried on the heads of every project's
-- repositories, read and written only on the system pool by the window's evaluator
-- (mergewindow.Run).
-- Nor on priority_members_fields_fill (20261206010102) or priority_members_order_fill
-- (20261206095644): their boot fills and progress reads use only the system pool, including
-- api's priorityMembersFieldsFilled and priorityMembersOrderFilled.
-- Nor on writing_check_events, word_records_cursor or the cancellation worker's
-- merge_group_cancel_events and merge_group_cancel_calls: only owner work touches them.
-- Their identity sequences are revoked too. This role migration sorts after main's
-- 20261207134734_event_write_ids, 20261209083726_primary_version_issue_lock_order,
-- 20261210003351_events_issue_person_events, 20261210003352_events_issue_session_writes,
-- 20261210232943_check_results_id_text, 20261211023000_refs_result_forms_owed and
-- 20261211023100_refs_forms_result_relay_trigger, after
-- 20261206095646_row_security_priority_field_writers, which restates main's
-- 20261206095642 recompute as security definer, after
-- 20261210105051_owner_lookup_session_writes_since_person,
-- 20261210180438_owner_lookup_document_anchor_target_asks,
-- 20261211150000_write_recipient_post_event, and every policy and source-metadata migration.
-- The catalog check holds the grants after every migration, including later forward migrations.
--
-- Postgres gives PUBLIC EXECUTE on each function it makes, so every role may call one. Ten
-- functions run as their owner (security definer) and write a table: user_threads_record,
-- delivery_change_log, priority_members_recompute, search_coverage_issue_refresh,
-- recompute_issue_session, issue_resolved_recompute and the question map's four bumps,
-- question_document_bump, question_owner_bump, question_project_bump and question_version_bump.
-- Through them a role that holds SELECT alone, such as the read login, could write rows and take
-- locks it may not take itself. So PUBLIC loses EXECUTE on each, and dispatch_app is granted it on
-- the five that a trigger function running as its invoker calls under the request role:
-- user_threads_record (user_threads_message, user_threads_comment, user_threads_ask),
-- delivery_change_log (the delivery tables' *_changed triggers), priority_members_recompute
-- (issues_priority_members_recompute, priority_tuples_priority_members_recompute),
-- search_coverage_issue_refresh (search_coverage_issues_refresh, search_coverage_artifacts_refresh,
-- search_coverage_artifact_versions_refresh) and question_owner_bump (messages_search_items_queue,
-- the function of 20261201082432's trigger on messages, which 20261203165018 gives the bumps of a
-- message's owner; and, on a database that ran that migration's first text, messages_question_revisions,
-- the function of its two triggers on messages, which no later migration replaces). Only trigger
-- functions that run as their owner call recompute_issue_session, issue_resolved_recompute and the
-- three other bumps (the nine *_question_revisions functions, 20261206023403), so dispatch_app gets
-- no grant on them. The owner keeps EXECUTE on all ten, so the system pool, the fills and those
-- triggers run as before. store's TestTheRequestRoleHoldsExactlyTheGrantsOfEachClass refuses
-- any other function that runs as its owner, is no trigger function and that PUBLIC may call,
-- unless its review there says it writes no table and answers nothing the read login cannot read
-- itself.
-- The read-only policy-rule functions keep PUBLIC EXECUTE: the read login runs every row-security
-- policy when it reads tables with policies, so those functions must remain callable by it.
--
-- dispatch_project_rank_order (20261207104630) is a read-only owner lookup. PUBLIC loses its
-- EXECUTE here. The past-time rank shadow calls it directly
-- as dispatch_app, so the role gets that one grant after its creation.
--
-- dispatch_session_writes_since_person (20261210105051) is the read-only owner lookup a session
-- write's advice counts its writes through (api's sessionWritesSinceHumanQuery), which the request
-- role calls directly. It keeps PUBLIC's EXECUTE, as the 37 owner lookups of
-- 20261129182417_owner_lookups do, by the rule of store's reviewedPublicCalls, which lists it and
-- them as readsOnly: a function that runs as its owner keeps that grant when it writes no table (it
-- is stable, so Postgres runs its statements read-only, which
-- TestTheRequestRoleHoldsExactlyTheGrantsOfEachClass holds) and answers nothing the read login
-- cannot read itself, and the read login reads every row of events through each policy's first
-- arm. dispatch_project_rank_order loses the grant above because its own migration chose to have
-- it reviewed in reviewedFunctionSecurity rather than admitted on reviewedPublicCalls, not by a
-- rule this lookup breaks. dispatch_app is granted EXECUTE on dispatch_session_writes_since_person
-- here. No other existing function privilege changes.
-- The anchor-target asks lookup (20261210180438) likewise answers ids alone and keeps PUBLIC's
-- EXECUTE; dispatch_app receives an explicit grant alongside the other direct lookup calls.
-- So does the keyed post recovery's creation-event lookup, dispatch_post_created_event
-- (20261211150000), which applies the existing event rule and answers one id alone.
--
-- The question map's four revision tables (20261203165018) take the grant on every table, as every
-- other table does: a request reads them under their policies (20261206023400 to 20261206023403),
-- and no request statement writes them, since only the owner-run bumps do, so the role migration
-- revokes nothing on them. main's refs_store_forms_owed (20261206140000) and
-- refs_result_forms_owed (20261211023000), class N as the other reference queues are, take it
-- too: a request's index of a text settles each one's row (refs.queueSettleSourceOwed), and the
-- relays of 20261206140100 and 20261211023100, which run as their invoker, write them.
-- pg_textsearch (20261208053027) likewise precedes these grants. Its pinned extension
-- script creates no table or sequence and no security-definer function. The function guards
-- treat its pg_depend extension members as they treat vector and btree_gin; this migration
-- changes none of the extension's own EXECUTE revokes and grants no blanket EXECUTE.
--
-- The catalog check holds every table's and sequence's grants to its class. This touches no table's rows.
-- The release before this one never takes the
-- role, so rollback is an image rollback, which leaves the role and its grants in place.

do $$
begin
  create role dispatch_app nologin nobypassrls noinherit;
exception
  when duplicate_object or unique_violation then
    null;
end
$$;

do $$
begin
  grant dispatch_app to current_user with set true, inherit false;
end
$$;

grant usage on schema public to dispatch_app;
grant select, insert, update, delete on all tables in schema public to dispatch_app;
grant usage, select, update on all sequences in schema public to dispatch_app;
alter default privileges in schema public grant select, insert, update, delete on tables to dispatch_app;
alter default privileges in schema public grant usage, select, update on sequences to dispatch_app;

revoke all on table public.search_coverage_counts, public.search_coverage_deltas, public.search_coverage_filled, public.search_items, public.priority_members_fields_fill, public.priority_members_order_fill, public.pull_request_closes, public.merge_window_verdicts, public.merge_window_passes, public.merge_window_post_attempts from dispatch_app;
revoke all on sequence public.search_coverage_deltas_id_seq, public.pull_request_closes_id_seq, public.merge_window_post_attempts_id_seq from dispatch_app;
revoke all on table public.writing_check_events, public.word_records_cursor, public.merge_group_cancel_events, public.merge_group_cancel_calls from dispatch_app;
revoke all on sequence public.writing_check_events_id_seq, public.merge_group_cancel_events_id_seq from dispatch_app;

revoke execute on function
  public.user_threads_record(uuid, text, text, text, timestamp with time zone, uuid, boolean, text, uuid),
  public.delivery_change_log(text, text, text, text, timestamp with time zone, timestamp with time zone),
  public.priority_members_recompute(text[], text, boolean),
  public.search_coverage_issue_refresh(text),
  public.recompute_issue_session(text, text),
  public.issue_resolved_recompute(text[], boolean),
  public.question_document_bump(uuid),
  public.question_owner_bump(text, uuid),
  public.question_project_bump(text),
  public.question_version_bump(uuid, integer)
  from public;
grant execute on function
  public.user_threads_record(uuid, text, text, text, timestamp with time zone, uuid, boolean, text, uuid),
  public.delivery_change_log(text, text, text, text, timestamp with time zone, timestamp with time zone),
  public.priority_members_recompute(text[], text, boolean),
  public.search_coverage_issue_refresh(text),
  public.question_owner_bump(text, uuid)
  to dispatch_app;

revoke execute on function public.dispatch_project_rank_order(text) from public;
grant execute on function public.dispatch_project_rank_order(text) to dispatch_app;

grant execute on function public.dispatch_session_writes_since_person(text, text) to dispatch_app;
grant execute on function public.dispatch_document_anchor_target_asks(uuid) to dispatch_app;
grant execute on function public.dispatch_bm25_candidates(text, text[], text, text, text, timestamptz, timestamptz, jsonb, text, text[], integer, integer, text[]) to dispatch_app;
grant execute on function public.dispatch_bm25_matches(text, text[], text, text, text, timestamptz, timestamptz, jsonb, text, text[], integer, integer, text[]) to dispatch_app;
grant execute on function public.dispatch_bm25_item_matches(text, text, text, text, boolean) to dispatch_app;
grant execute on function public.dispatch_post_created_event(text, text) to dispatch_app;
