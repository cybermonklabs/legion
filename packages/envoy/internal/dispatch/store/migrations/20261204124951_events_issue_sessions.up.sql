-- replaces: 20261204124951_events_issue_sessions.up.sql sha256:715a4415c9d525731e5a8c096c005875f53315efaee20135b4b78b0aefb3364b
-- replaces: 20261204124951_events_issue_sessions.up.sql sha256:a0f5153c1982a22f06e03a58121830ee70ce8336cca497e46c995bb0938f06b2
create function recompute_issue_session(p_issue_key text, p_session_id text) returns void language plpgsql as $$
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
$$;

create function events_issue_sessions_inserted() returns trigger language plpgsql as $$
begin
  insert into public.issue_sessions (issue_key, session_id, first_at)
  values (new.issue_key, new.actor->>'id', new.created_at)
  on conflict (issue_key, session_id) do update
     set first_at = excluded.first_at
   where excluded.first_at < public.issue_sessions.first_at;
  return null;
end;
$$;

create function events_issue_sessions_updated() returns trigger language plpgsql as $$
declare
  old_ok boolean := old.issue_key is not null and old.actor->>'kind' = 'session' and old.actor->>'id' is not null;
  new_ok boolean := new.issue_key is not null and new.actor->>'kind' = 'session' and new.actor->>'id' is not null;
  old_session text := old.actor->>'id';
  new_session text := new.actor->>'id';
begin
  if old_ok and new_ok then
    if (old.issue_key, old_session) = (new.issue_key, new_session) then
      perform public.recompute_issue_session(new.issue_key, new_session);
    elsif (old.issue_key, old_session) < (new.issue_key, new_session) then
      perform public.recompute_issue_session(old.issue_key, old_session);
      perform public.recompute_issue_session(new.issue_key, new_session);
    else
      perform public.recompute_issue_session(new.issue_key, new_session);
      perform public.recompute_issue_session(old.issue_key, old_session);
    end if;
  elsif old_ok then
    perform public.recompute_issue_session(old.issue_key, old_session);
  elsif new_ok then
    perform public.recompute_issue_session(new.issue_key, new_session);
  end if;
  return null;
end;
$$;

create function events_issue_sessions_deleted() returns trigger language plpgsql as $$
begin
  perform public.recompute_issue_session(old.issue_key, old.actor->>'id');
  return null;
end;
$$;

create function events_issue_sessions_truncated() returns trigger language plpgsql as $$
begin
  delete from public.issue_sessions;
  return null;
end;
$$;

create constraint trigger events_issue_sessions_inserted
  after insert on events
  deferrable initially deferred
  for each row
  when (new.issue_key is not null and new.actor->>'kind' = 'session' and new.actor->>'id' is not null)
  execute function events_issue_sessions_inserted();

create constraint trigger events_issue_sessions_updated
  after update of issue_key, actor, created_at on events
  deferrable initially deferred
  for each row
  when ((old.issue_key, old.actor, old.created_at) is distinct from (new.issue_key, new.actor, new.created_at)
        and ((old.issue_key is not null and old.actor->>'kind' = 'session' and old.actor->>'id' is not null)
          or (new.issue_key is not null and new.actor->>'kind' = 'session' and new.actor->>'id' is not null)))
  execute function events_issue_sessions_updated();

create constraint trigger events_issue_sessions_deleted
  after delete on events
  deferrable initially deferred
  for each row
  when (old.issue_key is not null and old.actor->>'kind' = 'session' and old.actor->>'id' is not null)
  execute function events_issue_sessions_deleted();

create trigger events_issue_sessions_truncated
  after truncate on events
  for each statement
  execute function events_issue_sessions_truncated();
