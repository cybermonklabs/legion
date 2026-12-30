-- The migrations that make these tables have lower numbers than the read-role cutover, whose
-- revoke would end a grant written there on a fresh database.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  if to_regclass('public.agent_activity') is not null then
    grant select (last_activity, open_asks, session_id) on public.agent_activity to dispatch_reader;
  end if;
  if to_regclass('public.agent_activity_fill') is not null then
    grant select (session_id, singleton) on public.agent_activity_fill to dispatch_reader;
  end if;
  if to_regclass('public.agent_roster') is not null then
    grant select (last_seen, session, session_id, state) on public.agent_roster to dispatch_reader;
  end if;
  if to_regclass('public.agent_roster_state') is not null then
    grant select (sent_at, sessions, singleton) on public.agent_roster_state to dispatch_reader;
  end if;
  if to_regclass('public.user_agent_unread') is not null then
    grant select (login, session_id, unread) on public.user_agent_unread to dispatch_reader;
  end if;
  if to_regclass('public.user_agent_unread_fill') is not null then
    grant select (login, session_id, singleton) on public.user_agent_unread_fill to dispatch_reader;
  end if;
end
$$;
