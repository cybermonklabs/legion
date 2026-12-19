-- 20261219003943_events_session_ties.up.sql — a session tied to a person after events of it or of its
-- conversation files were written takes those events and the expiries of their copies with it.
--
-- session_owners_lock_session_key runs dispatch_lock_session_key before each tie's insert, and
-- session_owners_rekey_events runs dispatch_rekey_session_events after it, for the session the tie
-- names, as session_owners_rekey_documents (20261219002212) runs the files' re-key;
-- 20261219003942 says what each writes and why.
--
-- This makes two triggers on session_owners, under SHARE ROW EXCLUSIVE on it for the catalog write
-- alone; it reads no row, and rewrites and refuses none. The release before ties sessions as this
-- one does, and each tie now re-keys the session's events. Rollback is an image rollback; the
-- triggers stay.
create trigger session_owners_lock_session_key before insert on public.session_owners
	for each row execute function public.dispatch_lock_session_key('session_id');
create trigger session_owners_rekey_events after insert on public.session_owners
	for each row execute function public.dispatch_rekey_session_events('session_id');
