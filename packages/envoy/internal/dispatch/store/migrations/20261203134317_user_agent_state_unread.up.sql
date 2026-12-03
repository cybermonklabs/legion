-- 20261203134317_user_agent_state_unread.up.sql
--
-- Keeps 20261203134314's user_agent_unread in step with user_agent_state (dispatch://INFRA-7293):
-- each Clear written, moved or deleted, and a truncate. Each row trigger is a deferred constraint
-- trigger so the pair's lock in user_agent_unread is taken at commit after every lock the
-- transaction's statements hold. Functions and triggers alone, in a migration of their own, so
-- the pre-deploy census exempts it from the table-size limit.
create function user_agent_unread_state() returns trigger language plpgsql as $$
declare
  v_xmin xid;
  v_cmin cid;
begin
  if tg_op = 'INSERT' then
    select xmin, cmin into v_xmin, v_cmin
      from public.user_agent_unread
     where login = lower(new.login) and session_id = new.session_id;
    if found and v_xmin = new.xmin and v_cmin::text::bigint > new.cmin::text::bigint then
      return null;
    end if;
    perform public.user_agent_unread_refresh(array[lower(new.login)], array[new.session_id]);
  elsif tg_op = 'DELETE' then
    perform public.user_agent_unread_refresh(array[lower(old.login)], array[old.session_id]);
  else
    perform public.user_agent_unread_refresh(
      array[lower(old.login), lower(new.login)],
      array[old.session_id, new.session_id]
    );
  end if;
  return null;
end;
$$;

create function user_agent_unread_state_truncated() returns trigger language plpgsql as $$
declare
  v_logins text[];
  v_sessions text[];
begin
  select coalesce(array_agg(p.login order by p.login, p.session_id), '{}'),
         coalesce(array_agg(p.session_id order by p.login, p.session_id), '{}')
    into v_logins, v_sessions
    from (
      select distinct lower(m.author->>'id') as login,
                      substr(m.target, length('session:') + 1) as session_id
        from public.messages m
       where m.issue_key is null
         and m.in_reply_to is null
         and m.target like 'session:%'
         and m.author->>'kind' = 'user'
    ) p;
  perform public.user_agent_unread_refresh(v_logins, v_sessions);
  return null;
end;
$$;

create constraint trigger user_agent_unread_state_inserted after insert on user_agent_state
  deferrable initially deferred
  for each row execute function user_agent_unread_state();

create constraint trigger user_agent_unread_state_updated after update of login, session_id, cleared_before on user_agent_state
  deferrable initially deferred
  for each row when ((old.login, old.session_id, old.cleared_before)
                     is distinct from (new.login, new.session_id, new.cleared_before))
  execute function user_agent_unread_state();

create constraint trigger user_agent_unread_state_deleted after delete on user_agent_state
  deferrable initially deferred
  for each row execute function user_agent_unread_state();

create trigger user_agent_unread_state_truncated after truncate on user_agent_state
  for each statement execute function user_agent_unread_state_truncated();
