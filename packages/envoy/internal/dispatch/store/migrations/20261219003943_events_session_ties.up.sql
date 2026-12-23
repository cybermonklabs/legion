-- A historical session tie no longer changes file or event subjects. Retire the tie writer's
-- session advisory lock; placement and the writers that derive subjects still take their locks.
-- This takes ACCESS EXCLUSIVE on session_owners for the catalog write only. It reads and
-- rewrites no rows. An image rollback leaves the trigger absent.
drop trigger session_owners_lock_session_key on public.session_owners;
