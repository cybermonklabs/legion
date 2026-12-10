-- 20261202234015_limited_member_own_writes.up.sql — a limited member's own deployment-wide
-- writes commit as on main: delivery_change_log, the function that writes one row of the delivery
-- change log for the write that fired a trigger, runs as its owner, and a second policy of
-- projects admits the project a request creates for its own person as the list formula admits it
-- (plan D5).
--
-- delivery_change_log (0100_delivery_changes) inserts one delivery_changes row, takes the change
-- log's lock and notifies delivery_changes. The triggers of the Delivery tables call it for each
-- write of theirs (delivery_pull_requests_changed, delivery_runs_changed,
-- delivery_run_jobs_changed, delivery_session_groups_changed and delivery_settings_changed), so a
-- request's write of a session group, a group's members or the delivery settings writes its row
-- under the request role. delivery_changes has row security
-- (20261128165823_row_security_delivery_changes), and its policy passes a row that names no repository
-- only to an open viewer. A session group and the delivery settings name no repository, so, run as
-- its invoker, the function's insert failed the policy's WITH CHECK (42501) for a limited member,
-- whose viewer is never open, and her write of a group or of the settings answered 404 with every
-- project public.
--
-- The row is the change log's record of the caller's own write: its kind, repository, ref and
-- times are the ones the trigger read from the row that write changed, which the request's own
-- policies admitted. So the function is replaced as security definer, with search_path pinned to
-- pg_catalog, public and delivery_changes named by its schema, as the other owner-run functions of
-- this release are (20261128165628_row_security_functions): the table's owner bypasses row
-- security, which is not forced, so the insert writes the row whatever the writer's viewer sees.
-- The body is the one it replaces. It writes only that one row, reads no row, and returns nothing
-- to the trigger that called it. Reads are unchanged: delivery_changes' policy judges every read
-- as before.
--
-- projects' policy (20261128165629_row_security_projects) judges a row against the projects the
-- viewer sees, a list the request read before a new row existed, so a limited member's new
-- project, which no list names yet, failed its WITH CHECK, and then the USING an INSERT ...
-- RETURNING applies to the row it returns, and her create answered 404 where main answers 201.
-- A create stores the project's default assignee as its owner (projects_owner_from_default,
-- 20261116015736), which is the creator's own person where the create names none, and the list
-- formula (access.VisibleProjectsSQL) admits a project its person sees, an owner among them,
-- where it is public or the credential is the person's browser. So projects gets a second
-- policy, own_project, whose USING and WITH CHECK each admit a row whose owner is the viewer's
-- person and which is public or met through the person's browser, its viewer credential of kind
-- user (model.CallerCredentialOf, whose kind is the request's own caller's), as the formula
-- admits it, and nothing wider: every row it passes is one the list a later request reads names,
-- so no read answers otherwise, and an agent credential whose list does not name a private
-- project its person owns still reads none of it. A create that names another person, whose
-- project it then is, stays refused for her. The project.created event of the create is
-- appended as the owner (api's createProjectFrom).
--
-- Like viewer, own_project is permissive, for all commands and to public. Postgres passes a row
-- that any permissive policy of the command passes, joining their USING expressions with OR, and
-- their WITH CHECK expressions with OR, for every command, an INSERT's RETURNING and an UPDATE's
-- read of the rows it changes among them. So the table admits the rows one viewer policy with
-- this arm added to its three would admit: the viewer arms pass every row they passed before, and
-- own_project adds the owner's rows alone. It is a policy of its own rather than a change of
-- viewer since ALTER POLICY is off the census's list of the statements that keep its catalog
-- reads on (pgmigrate's listedKind), which would take the table-size exemption and the
-- concurrent index exception from every pending migration after this one; CREATE POLICY is on
-- it. viewer stays the policy every class of plan D4 holds (store's
-- TestEveryTableIsClassedForRowSecurity).
--
-- CREATE OR REPLACE FUNCTION writes the function's row of pg_proc alone. CREATE POLICY writes the
-- policy's pg_policy row and takes ACCESS EXCLUSIVE on projects for the moment it runs, bounded by
-- the runner's lock_timeout and tried again as every lock wait is, and reads no row, so the census
-- admits the migration at any table size (pgmigrate's catalog-only kinds). It neither reads,
-- rewrites nor refuses any row, and the census answers 0. The release before this one runs as the
-- owner, for whom the function writes the row it wrote before and no policy applies, so rollback
-- is an image rollback alone. store's
-- TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole holds how the function runs,
-- and api's TestEveryWriteRouteAnswersAsWithEveryProjectPublicForEachCaller makes each group
-- route, the settings and a project's create as a limited member.
--
-- It names no role, so it comes before 20261209203104_dispatch_app_role.

-- The smallest whole second at which one attempt at this lock was granted in at least 90% of the
-- times of each sample of the production database's locks (96.4% and 93.9%); the lock test's
-- heldTableWaits gives the samples and their waits.
set local lock_timeout = '16s';

create or replace function public.delivery_change_log(p_kind text, p_run_kind text, p_repo text, p_ref text, p_old timestamptz, p_new timestamptz)
returns void language plpgsql security definer set search_path = pg_catalog, public as $$
begin
  perform pg_advisory_xact_lock(6900, 0);
  insert into public.delivery_changes (kind, run_kind, repo, ref, t_old, t_new)
    values (p_kind, p_run_kind, p_repo, p_ref, p_old, p_new);
  perform pg_notify('delivery_changes', '');
end $$;

create policy own_project on public.projects for all to public
	using (projects.owner = (select dispatch_viewer_person())
		and (projects.visibility = 'public' or (select dispatch_viewer_credential()->>'kind') = 'user'))
	with check (projects.owner = (select dispatch_viewer_person())
		and (projects.visibility = 'public' or (select dispatch_viewer_credential()->>'kind') = 'user'));
