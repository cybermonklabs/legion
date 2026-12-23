-- Tie rows take the shared placement lock in their key trigger. They no longer change the
-- historical parties of any existing source, so there is no exclusive lock to upgrade to.
drop trigger if exists session_owners_lock_session_key on public.session_owners;
