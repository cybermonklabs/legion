-- 20261203201347_member_kind_announced.up.sql — a change of a person's member kind notifies
-- dispatch_access_changed (INFRA-7328, R5).
--
-- A person's member kind (people.member_kind, 'full' where no row holds the person) decides what
-- every credential of that person sees: a limited member reads only the projects an access list
-- names, a full member every public project too. access.SetVisibility, the access list's and the
-- groups' writes and record_project_made_private notify dispatch_access_changed
-- (store.AccessChangedChannel), on which every Dispatch process resolves each open socket's viewer
-- again and ends the subscriptions of a caller who came to see otherwise
-- (api.Background.AccessChanged, docs.Service.AccessChanged). A write of member_kind notified
-- nothing, so a full member made limited went on receiving a public project's events on an open
-- /ws/live subscription until its next heartbeat (TestARevokedReaderSeesNothingThroughAStaleProjection,
-- its third fixture). announce_member_kind_changed notifies the channel after each statement that
-- inserts or deletes a people row or updates its member_kind, since an inserted row can make a
-- person no row held a limited member and a deleted one a full member. It carries no payload, as no
-- other notice of the channel does, and Postgres delivers the identical notices of one transaction
-- once, at its commit and only if it commits.
--
-- The function writes nothing and reads nothing, so it runs as its invoker, the writer of the
-- statement (store.TestEveryTriggerAndFunctionDeclaresHowItRunsUnderTheRequestRole lists it).
-- CREATE FUNCTION writes pg_proc and CREATE TRIGGER pg_trigger alone (pgmigrate's catalog-only
-- kinds): no row is read, rewritten or refused, and the census answers 0. A release whose
-- cmd/dispatch listens on the channel hears the notice; one that does not (main before
-- INFRA-6668's merge) hears nothing, and a notice no process listens for does nothing. So a
-- rollback is an image rollback alone, which leaves the trigger in place.

create function public.announce_member_kind_changed() returns trigger
language plpgsql
as $$
begin
	perform pg_notify('dispatch_access_changed', '');
	return null;
end
$$;

create trigger announce_member_kind_changed
	after insert or delete or update of member_kind on public.people
	for each statement
	execute function public.announce_member_kind_changed();
