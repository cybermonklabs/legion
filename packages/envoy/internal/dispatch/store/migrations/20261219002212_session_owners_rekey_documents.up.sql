-- Keep the existing session lock for the session-owner write. A tie does not
-- re-key the session's documents or their children.
create trigger session_owners_lock_session_key before insert on public.session_owners
	for each row execute function public.dispatch_lock_session_key('session_id');
