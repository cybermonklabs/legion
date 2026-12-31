drop trigger zz_row_security_stamp on public.issue_sessions;
drop trigger zz_row_security_stamp_unfilled on public.issue_sessions;
drop function public.issue_sessions_row_security_stamp();
do $restore$
begin
  execute $function$create or replace function public.recompute_issue_session(p_issue_key text, p_session_id text) returns void language plpgsql as $$
declare
  earliest timestamptz;
begin
  -- Create or lock the pair's row atomically in one statement so concurrent inserts, updates and
  -- deletes of the pair serialize on this row with no gap between existence check and lock.
  insert into public.issue_sessions (issue_key, session_id, first_at)
  values (p_issue_key, p_session_id, 'infinity')
  on conflict (issue_key, session_id) do update
     set first_at = public.issue_sessions.first_at;

  select min(e.created_at)
    into earliest
    from public.events e
   where e.issue_key = p_issue_key
     and e.actor->>'kind' = 'session'
     and e.actor->>'id' = p_session_id;

  if earliest is null then
    delete from public.issue_sessions s
     where s.issue_key = p_issue_key
       and s.session_id = p_session_id;
  else
    update public.issue_sessions s
       set first_at = earliest
     where s.issue_key = p_issue_key
       and s.session_id = p_session_id;
  end if;
end;
$$;$function$;
end $restore$;
alter function public.recompute_issue_session(text, text) security definer;
alter function public.recompute_issue_session(text, text) set search_path = pg_catalog, public, pg_temp;
revoke all on function public.recompute_issue_session(text, text) from public;
do $restore$
begin
  execute $function$create or replace function public.events_issue_sessions_inserted() returns trigger language plpgsql as $$
begin
  insert into public.issue_sessions (issue_key, session_id, first_at)
  values (new.issue_key, new.actor->>'id', new.created_at)
  on conflict (issue_key, session_id) do update
     set first_at = excluded.first_at
   where excluded.first_at < public.issue_sessions.first_at;
  return null;
end;
$$;$function$;
end $restore$;
alter function public.events_issue_sessions_inserted() security definer;
alter function public.events_issue_sessions_inserted() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.events_issue_sessions_inserted() from public;
