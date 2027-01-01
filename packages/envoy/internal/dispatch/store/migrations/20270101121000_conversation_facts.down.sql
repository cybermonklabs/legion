-- A server whose reads of a direct conversation ask these functions fails on each such read while they are gone.
-- Run this file after the last such server has stopped.
drop function public.dispatch_conversation_first(text, uuid);
drop function public.dispatch_session_of_another(text, text);

delete from public.schema_migrations where version = 20270101121000;
