-- A server that asks this function refuses each token that names an agent, and records no use, while it is gone.
-- Run this file after the last such server has stopped.
drop function public.dispatch_session_closed_to(text, text);

delete from public.schema_migrations where version = 20270102061500;
