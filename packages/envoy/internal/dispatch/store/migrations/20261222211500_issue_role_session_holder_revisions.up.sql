-- 20261222211500_issue_role_session_holder_revisions.up.sql — the revision triggers on
-- issue_role_session_holders, beside the ones on issue_role_holders (migration
-- 20261202231036_issue_role_holder_revisions).
--
-- The role-holder set's revision rises by one with each transaction that changes a pair of the
-- set, from any build. The routes answer the set folded from issue_role_session_holders (migration
-- 20261203183106_issue_role_holders_by_session), so a write that changes its pairs and moves no row
-- of issue_role_holders raised nothing: a publication of the release before this one that names
-- no holder, over an issue whose copy in issue_role_holders a roll left empty, clears the answered
-- set and deletes no row there. These triggers run issue_role_holders_revise, that migration's
-- function, after each row a statement inserts into or deletes from issue_role_session_holders,
-- and after each update whose old and new pair differ in role or session, so a change of a claim,
-- of works_step, of daemon_proven or of recorded_at alone raises nothing. The function raises the
-- revision once per transaction, whichever table's rows it changes, and nothing for a
-- transaction that set legion.role_holder_revision: a role-holder write of this build, which
-- raises it itself where the fold it answers changes a pair (api/issue_role_holders.go). A write
-- of another build that adds or removes a session the fold does not answer raises it too; the
-- release before this one deletes and inserts every pair at each publication, so it raises it
-- there anyway.
--
-- Locks: the migration takes issue_role_session_holders SHARE ROW EXCLUSIVE, the lock each CREATE
-- TRIGGER takes, before the first one, and no other table. A role-holder write of a serving build
-- takes that table first (its delete of the by-session set is the data-modifying CTE of its first
-- statement), so it waits for the migration's short transaction and the two cannot deadlock; a
-- read does not wait.
lock table public.issue_role_session_holders in share row exclusive mode;

create trigger issue_role_session_holders_revise_insert after insert on public.issue_role_session_holders
  for each row execute function public.issue_role_holders_revise();
create trigger issue_role_session_holders_revise_delete after delete on public.issue_role_session_holders
  for each row execute function public.issue_role_holders_revise();
create trigger issue_role_session_holders_revise_update after update of role, session on public.issue_role_session_holders
  for each row when (old.role is distinct from new.role or old.session is distinct from new.session)
  execute function public.issue_role_holders_revise();
