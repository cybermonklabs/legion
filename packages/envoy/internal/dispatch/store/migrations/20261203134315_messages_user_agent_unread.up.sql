-- 20261203134315_messages_user_agent_unread.up.sql
--
-- Keeps 20261203134314's user_agent_unread in step with messages (dispatch://INFRA-7293): each
-- session reply inserted under a person's direct root, each update of created_at, author,
-- in_reply_to, target or issue_key, each delete of a direct root or reply, and a truncate.
-- Triggers rather than writes in Go handlers for 20261203101021's reason: pods of the release
-- before this one write messages during a rolling deploy, the end-to-end seed updates created_at
-- and deletes messages directly, and tests insert rows in bare SQL.
--
-- Each row trigger is a constraint trigger deferred to the commit, as 20261203101021's are, so
-- the pair's row lock in user_agent_unread is taken after every lock the transaction's statements
-- took. When one statement inserts many replies for the same (login, session_id) pair, the first
-- deferred trigger recounts the pair with every row of that statement visible and stamps the row's
-- xmin and cmin; subsequent triggers from the same statement see v_xmin = new.xmin and
-- v_cmin > new.cmin and skip the redundant recount. On delete, a pair that already holds no row in
-- user_agent_unread cannot become positive from a delete, so it is skipped without walking. Every
-- deleted reply fires, whoever wrote it, not only a session's: in_reply_to's foreign key
-- (0013, no action) lets a reply go only with its descendants, and the walk up from a deleted
-- reply whose parent the same transaction deleted finds no root, so the pair is counted again by
-- the topmost deleted message of the subtree, whose parent is still there (or which is the root),
-- and that one may be a person's own reply above the session's.
--
-- Functions and triggers alone, in a migration of their own, so the pre-deploy census exempts the
-- migration from its table-size limit (internal/pgmigrate/exempt.go): create trigger takes
-- SHARE ROW EXCLUSIVE on messages and reads none of its rows.
create function user_agent_unread_messages() returns trigger language plpgsql as $$
declare
  v_old_login text;
  v_old_session text;
  v_new_login text;
  v_new_session text;
  v_xmin xid;
  v_cmin cid;
begin
  if tg_op = 'INSERT' then
    select login, session_id into v_new_login, v_new_session
      from public.user_agent_unread_root_pair(new.in_reply_to);
    if v_new_login is null then
      return null;
    end if;
    select xmin, cmin into v_xmin, v_cmin
      from public.user_agent_unread
     where login = v_new_login and session_id = v_new_session;
    if found and v_xmin = new.xmin and v_cmin::text::bigint > new.cmin::text::bigint then
      return null;
    end if;
    perform public.user_agent_unread_refresh(array[v_new_login], array[v_new_session]);
  elsif tg_op = 'DELETE' then
    if old.in_reply_to is null then
      if old.issue_key is null and old.target like 'session:%' and old.author->>'kind' = 'user' then
        v_old_login := lower(old.author->>'id');
        v_old_session := substr(old.target, length('session:') + 1);
      end if;
    else
      select login, session_id into v_old_login, v_old_session
        from public.user_agent_unread_root_pair(old.in_reply_to);
    end if;
    if v_old_login is null then
      return null;
    end if;
    if not exists (
      select 1 from public.user_agent_unread
       where login = v_old_login and session_id = v_old_session
    ) then
      return null;
    end if;
    perform public.user_agent_unread_refresh(array[v_old_login], array[v_old_session]);
  else
    if old.in_reply_to is null then
      if old.issue_key is null and old.target like 'session:%' and old.author->>'kind' = 'user' then
        v_old_login := lower(old.author->>'id');
        v_old_session := substr(old.target, length('session:') + 1);
      end if;
    else
      select login, session_id into v_old_login, v_old_session
        from public.user_agent_unread_root_pair(old.in_reply_to);
    end if;
    if new.in_reply_to is null then
      if new.issue_key is null and new.target like 'session:%' and new.author->>'kind' = 'user' then
        v_new_login := lower(new.author->>'id');
        v_new_session := substr(new.target, length('session:') + 1);
      end if;
    else
      select login, session_id into v_new_login, v_new_session
        from public.user_agent_unread_root_pair(new.in_reply_to);
    end if;
    perform public.user_agent_unread_refresh(
      array[v_old_login, v_new_login],
      array[v_old_session, v_new_session]
    );
  end if;
  return null;
end;
$$;

create function user_agent_unread_messages_truncated() returns trigger language plpgsql as $$
begin
  delete from public.user_agent_unread;
  return null;
end;
$$;

create constraint trigger user_agent_unread_message_inserted after insert on messages
  deferrable initially deferred
  for each row when (new.in_reply_to is not null and new.author->>'kind' = 'session')
  execute function user_agent_unread_messages();

create constraint trigger user_agent_unread_message_updated after update of created_at, author, in_reply_to, target, issue_key on messages
  deferrable initially deferred
  for each row when ((old.created_at, old.author, old.in_reply_to, old.target, old.issue_key)
                     is distinct from (new.created_at, new.author, new.in_reply_to, new.target, new.issue_key))
  execute function user_agent_unread_messages();

create constraint trigger user_agent_unread_message_deleted after delete on messages
  deferrable initially deferred
  for each row when ((old.in_reply_to is null and old.issue_key is null and old.target like 'session:%' and old.author->>'kind' = 'user')
                     or old.in_reply_to is not null)
  execute function user_agent_unread_messages();

create trigger user_agent_unread_messages_truncated after truncate on messages
  for each statement execute function user_agent_unread_messages_truncated();
