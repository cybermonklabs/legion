-- 20261229060000_check_scope_trigger_owners.up.sql — a write marks the checks of every issue that it concerns, whoever
-- makes it.
--
-- These trigger functions look for the issues whose checks a write can change. With the rights of the writer they miss
-- each issue that a row policy hides from the writer. Its checks are then not settled again, and no error says so. So
-- they run as their owner. They answer nothing to the writer. What they call runs with their rights then, so the
-- functions below them keep the rights of their callers.
--
-- search_path names public before pg_temp, so each table in their texts is the one in public.
--
-- create or replace function takes both back, unless the new text says them again
-- (TestAReplacedFunctionKeepsRunningAsItsOwner).
--
-- Only the rights of functions change. That locks no table, and an image rollback needs nothing.
alter function public.check_scope_owe_applicability() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_scope_owe_applicability() from public;

alter function public.check_scope_owe_document_version() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_scope_owe_document_version() from public;

alter function public.check_scope_owe_former_head() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_scope_owe_former_head() from public;

alter function public.check_scope_owe_head() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_scope_owe_head() from public;

alter function public.check_scope_owe_link() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_scope_owe_link() from public;

alter function public.check_scope_owe_window_repository() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_scope_owe_window_repository() from public;

alter function public.check_states_owe_issue_tree() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_issue_tree() from public;

alter function public.check_states_owe_merge_basis() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_merge_basis() from public;

alter function public.check_states_owe_project() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_project() from public;

alter function public.check_states_owe_project_approval_requirement() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_project_approval_requirement() from public;

alter function public.check_states_owe_reparented_approval() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_reparented_approval() from public;

alter function public.check_states_owe_verification_approval() security definer set search_path = pg_catalog, public, pg_temp;
revoke all on function public.check_states_owe_verification_approval() from public;
