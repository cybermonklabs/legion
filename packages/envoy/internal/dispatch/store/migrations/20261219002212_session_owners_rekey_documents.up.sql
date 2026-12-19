-- 20261219002212_session_owners_rekey_documents.up.sql — a session tied to a person after its
-- conversation files were written takes those files and every row they own with it.
--
-- session_owners_rekey_documents runs dispatch_rekey_session_documents (20261219002211, which says
-- what it writes and why) after each tie's insert, for the session the tie names: a file of a
-- session of no project has as its parties that session and each person session_owners ties it to.
--
-- This makes one trigger on session_owners, under SHARE ROW EXCLUSIVE on it for the catalog write
-- alone; it reads no row, and rewrites and refuses none. The release before ties sessions as this
-- one does, and each tie now re-keys the files. Rollback is an image rollback; the trigger stays.
create trigger session_owners_rekey_documents after insert on public.session_owners
	for each row execute function public.dispatch_rekey_session_documents('session_id');
