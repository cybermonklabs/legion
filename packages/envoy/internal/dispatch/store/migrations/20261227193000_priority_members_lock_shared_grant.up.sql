-- events_session_title, the trigger on events, calls this lock with the writer's own rights, and a request
-- writes events as dispatch_app. The other functions that keep priority_members are called by functions that
-- run as their owner, or by the fills, which connect as the owner.
grant execute on function public.priority_members_lock_shared() to dispatch_app;
