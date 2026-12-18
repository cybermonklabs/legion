-- 20261218184401_rls_key_events.up.sql — events' key: subject_project, the project an event belongs
-- to, or, for an event of no project, subject_owner and subject_parties.
--
-- main's own project_key is one of the event's three owner columns (unique with seq), set only on a
-- project's events, so the stored key is a column of its own. The key trigger events_keys sets the
-- three on each insert (dispatch_keys_of_event, 20261218184400), so every event appended from this
-- migration on, by this release or the one before, is keyed by its own insert; store.FillKeys keys
-- the events stored before it. An event never changes its owner columns after its insert, so the
-- trigger fires on insert alone. The check num_nonnulls(subject_project, subject_owner) = 1 lands in
-- flip slice 3, after its guard reads the fill done: a check added here, even not valid, would hold
-- every later update, the outbox's record of each unpublished event the fill has not reached among
-- them (outbox.recordBatch), which the release before runs too.
--
-- Catalog changes alone: no column has a default, so each add writes one pg_attribute row under a
-- brief ACCESS EXCLUSIVE on events, and the trigger takes SHARE ROW EXCLUSIVE and reads no row. It
-- rewrites and refuses no row. The release before neither reads nor writes the columns; rollback is
-- an image rollback, and the columns and the trigger stay.
alter table public.events add column subject_project text;
alter table public.events add column subject_owner text;
alter table public.events add column subject_parties text[];
create trigger events_keys before insert on public.events
	for each row execute function public.dispatch_keys_of_event();
