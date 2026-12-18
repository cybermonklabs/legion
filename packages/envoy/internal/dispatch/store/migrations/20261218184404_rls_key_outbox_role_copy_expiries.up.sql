-- 20261218184404_rls_key_outbox_role_copy_expiries.up.sql — outbox_role_copy_expiries' key: its
-- event's subject, project_key, or for an event of no project owner and parties.
--
-- The key trigger outbox_role_copy_expiries_keys sets the three on each insert, and on an update of
-- event_id, from the subject of the event event_id names as dispatch_subject_of_event computes it
-- from that event's own columns (dispatch_keys_from_event, 20261218184400), so an expiry of an event
-- the fill has not reached is keyed too; store.FillKeys keys the rows stored before it. The trigger
-- alone holds it: main gives the table no foreign key to events, and an issue's move re-keys its
-- issue's events' rows (20261218184406). The check num_nonnulls(project_key, owner) = 1 lands in flip
-- slice 3, after its guard.
--
-- Catalog changes alone: no column has a default, so each add writes one pg_attribute row under a
-- brief ACCESS EXCLUSIVE on the table, and the trigger takes SHARE ROW EXCLUSIVE and reads no row. It
-- rewrites and refuses no row. The release before neither reads nor writes the columns; rollback is
-- an image rollback, and the columns and the trigger stay.
alter table public.outbox_role_copy_expiries add column project_key text;
alter table public.outbox_role_copy_expiries add column owner text;
alter table public.outbox_role_copy_expiries add column parties text[];
create trigger outbox_role_copy_expiries_keys before insert or update of event_id on public.outbox_role_copy_expiries
	for each row execute function public.dispatch_keys_from_event('owner');
