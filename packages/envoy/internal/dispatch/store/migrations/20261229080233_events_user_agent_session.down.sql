-- Run by hand outside a transaction. Without this index the propagation can scan unrelated rows.
drop index concurrently if exists public.events_user_agent_session;
