-- 20261219002212_session_owners_rekey_documents.up.sql — a session tied to a person after its
-- conversation files were written takes those files and every row they own with it.
--
-- session_owners_lock_session_key runs dispatch_lock_session_key before each tie's insert, and
-- session_owners_rekey_documents runs dispatch_rekey_session_documents after it, for the session
-- the tie names (20261219002211 says what each writes and why): a file of a session of no project
-- has as its parties that session and each person session_owners ties it to.
--
-- This makes two triggers on session_owners, under SHARE ROW EXCLUSIVE on it for the catalog write
-- alone; it reads no row, and rewrites and refuses none. The release before ties sessions as this
-- one does, and each tie now takes the lock and re-keys the files. Rollback is an image rollback;
-- the triggers stay.
create trigger session_owners_lock_session_key before insert on public.session_owners
	for each row execute function public.dispatch_lock_session_key('session_id');
create trigger session_owners_rekey_documents after insert on public.session_owners
	for each row execute function public.dispatch_rekey_session_documents('session_id');
