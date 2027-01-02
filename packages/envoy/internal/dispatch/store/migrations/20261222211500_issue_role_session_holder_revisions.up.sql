-- 20261222211500_issue_role_session_holder_revisions.up.sql — the revision triggers on
-- issue_role_session_holders, beside the ones on issue_role_holders (migration
-- 20261202231036_issue_role_holder_revisions).
--
-- The role-holder set's revision follows the pairs of its per-role fold, whichever build writes
-- them. The routes answer the set folded from issue_role_session_holders (migration
-- 20261203183106_issue_role_holders_by_session), so a write that changes its pairs and moves no row
-- of issue_role_holders raised nothing: a publication of the release before this one that names
-- no holder, over an issue whose copy in issue_role_holders a roll left empty, clears the answered
-- set and deletes no row there. These triggers run issue_role_holders_revise, the function of
-- migration 20261202231036_issue_role_holder_revisions, after each row a statement inserts into or
-- deletes from issue_role_session_holders, and after each update whose old and new pair differ in role or session, so a change of a claim,
-- of works_step, of daemon_proven or of recorded_at alone raises nothing. The function raises the
-- revision once per transaction, whichever table's rows it changes, and nothing for a
-- transaction that set legion.role_holder_revision: a role-holder write of this build, which
-- raises it itself where the per-role fold changes a pair (api/issue_role_holders.go). A write
-- of another build that adds or removes a session the fold leaves out raises it too.
--
-- Locks: the migration takes issue_role_session_holders SHARE ROW EXCLUSIVE, the lock each CREATE
-- TRIGGER takes, before the first one, and no other table. It takes one lock, so no order of a
-- serving role-holder write's locks can deadlock with it: the write waits for the migration's
-- short transaction, or the migration for the write's. A read does not wait. The migration waits
-- under a 500 ms lock_timeout, so the writes that queue behind its request wait half a second at
-- most; then the runner rolls the attempt back and applies the migration again.
set local lock_timeout = '500ms';

lock table public.issue_role_session_holders in share row exclusive mode;

create trigger issue_role_session_holders_revise_insert after insert on public.issue_role_session_holders
  for each row execute function public.issue_role_holders_revise();
create trigger issue_role_session_holders_revise_delete after delete on public.issue_role_session_holders
  for each row execute function public.issue_role_holders_revise();
create trigger issue_role_session_holders_revise_update after update of role, session on public.issue_role_session_holders
  for each row when (old.role is distinct from new.role or old.session is distinct from new.session)
  execute function public.issue_role_holders_revise();
