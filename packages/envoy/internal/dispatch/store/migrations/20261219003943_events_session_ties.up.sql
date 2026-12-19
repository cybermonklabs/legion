-- 20261219003943_events_session_ties.up.sql — a session tied to a person after events of its
-- conversation files were written takes those events and the expiries of their copies with it.
--
-- session_owners_rekey_events runs dispatch_rekey_session_events (20261219003942, which says what it
-- writes and why) after each tie's insert, for the session the tie names, after 4k's
-- session_owners_rekey_documents (20261219002212) re-keys the files, since its name sorts after it.
--
-- This makes one trigger on session_owners, under SHARE ROW EXCLUSIVE on it for the catalog write
-- alone; it reads no row, and rewrites and refuses none. The release before ties sessions as this
-- one does, and each tie now re-keys the files' events. Rollback is an image rollback; the trigger
-- stays.
create trigger session_owners_rekey_events after insert on public.session_owners
	for each row execute function public.dispatch_rekey_session_events('session_id');
