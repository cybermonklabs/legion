-- replaces: 20261105093507_user_agent_thread_dismissed_clear.up.sql sha256:0413cf9a457695d85b66ca3f5c2ba11f1f5a9ad71a921d3c5c6b83a871c61448
-- replaces: 20261105093507_user_agent_thread_dismissed_clear.up.sql sha256:bf0f8472ba55f1c011bd7d8d3d6544adc782648c4b832dbfbd02ee86ca224b08
-- replaces: 20261105093507_user_agent_thread_dismissed_clear.up.sql sha256:e2333a8926d1a793f79e40299cb472627fe34d00150aaecda33ef818e687227a
create function user_agent_thread_dismissed_clear() returns trigger language plpgsql as $$
declare
  v_root uuid := new.id;
  v_parent uuid := new.in_reply_to;
  v_depth integer := 0;
begin
  -- A root is dismissed by the person who sent it; a root's own insert can clear nothing, and a
  -- write by anyone but the session leaves the mark where it is.
  if new.in_reply_to is null or new.author->>'kind' <> 'session' then
    return null;
  end if;
  while v_parent is not null and v_depth < 64 loop
    v_root := v_parent;
    select in_reply_to into v_parent from messages where id = v_root;
    v_depth := v_depth + 1;
  end loop;
  perform 1 from messages where id = v_root for key share;
  delete from user_agent_thread_dismissed where message_id = v_root;
  return null;
end;
$$;

create trigger user_agent_thread_dismissed_clear after insert on messages
  for each row execute function user_agent_thread_dismissed_clear();
