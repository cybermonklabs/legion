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
-- its third fixture). announce_member_kind_changed notifies the channel for each row that moves a
-- person's member kind: an inserted row that is not 'full' (a person no row holds reads as a full
-- member), a deleted row that was not 'full', an update that changes member_kind, and an update
-- that moves a limited member's row to another email. The three triggers are row triggers with
-- those conditions, so a statement that moves no member kind notifies nothing: the sign-in's
-- record of a person (store.PgPeopleStore.Record, an insert that does nothing for a person a row
-- holds), which every IAP or header sign-in makes, fires none of them. The notice carries no
-- payload, as no other notice of the channel does, and Postgres delivers the identical notices of
-- one transaction once, at its commit and only if it commits.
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

create trigger announce_member_kind_inserted
	after insert on public.people
	for each row
	when (new.member_kind <> 'full')
	execute function public.announce_member_kind_changed();

create trigger announce_member_kind_deleted
	after delete on public.people
	for each row
	when (old.member_kind <> 'full')
	execute function public.announce_member_kind_changed();

create trigger announce_member_kind_updated
	after update of email, member_kind on public.people
	for each row
	when (old.member_kind <> new.member_kind or (old.email <> new.email and new.member_kind <> 'full'))
	execute function public.announce_member_kind_changed();
