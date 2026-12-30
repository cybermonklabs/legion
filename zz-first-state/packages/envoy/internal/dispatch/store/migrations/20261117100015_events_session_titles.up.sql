-- replaces: 20261117100015_events_session_titles.up.sql sha256:2e049917ee6abab0b105b224dfe7ececd3eba2b8e64b21d475e1f331abb95bff
-- replaces: 20261117100015_events_session_titles.up.sql sha256:9a7c51bd7cecb0abd1482711aee21af1f12838c25497788885a328fa362ac75c
-- replaces: 20261117100015_events_session_titles.up.sql sha256:b3ac2437214f3b5a90ac27eba9db97a388d0341938ea08051488d1ae4684cc8e
create function events_session_title() returns trigger language plpgsql as $$
begin
  insert into session_titles (session_id, title, titled_at)
  values (new.actor->>'id', new.actor->'origin'->>'session_title', new.created_at)
  on conflict (session_id) do update
     set title = excluded.title, titled_at = excluded.titled_at
   where excluded.titled_at > session_titles.titled_at;
  return null;
end;
$$;
create constraint trigger events_session_title after insert on events
  deferrable initially deferred
  for each row when (new.actor->>'kind' = 'session' and new.actor->>'id' is not null
                     and nullif(new.actor->'origin'->>'session_title', '') is not null)
  execute function events_session_title();
