-- A server whose list of an agent's answers asks dispatch_session_hidden fails on each such list while the function is gone.
-- Run this file after the last such server has stopped.
drop function public.dispatch_session_hidden(text, jsonb);

delete from public.schema_migrations where version = 20270101145500;
