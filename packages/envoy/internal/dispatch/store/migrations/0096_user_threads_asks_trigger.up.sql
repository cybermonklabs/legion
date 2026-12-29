-- replaces: 0096_user_threads_asks_trigger.up.sql sha256:2a27450c0f497c9eea80145e8273084ba12e1078d453fd8bfe502b2cc6e63fc4
-- replaces: 0096_user_threads_asks_trigger.up.sql sha256:f6ecf3b860ea7c3afdc14082216c9eb44e9d8b552b346cbd6530a681aa4025e9
-- replaces: 0096_user_threads_asks_trigger.up.sql sha256:62be94dd4a821c3242c67392c5f1cc4738c99fe0d71d658cb3b7733540ade3ba
create function user_threads_ask() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' and new.author->>'kind' = 'user' then
    perform user_threads_record(
      new.id, 'ask', 'user', new.author->>'id', new.created_at, null, false,
      new.issue_key, new.artifact_id
    );
  end if;
  if new.answer->>'user' is not null and (tg_op = 'INSERT' or new.answer is distinct from old.answer) then
    perform user_threads_record(
      new.id, 'ask', 'user', new.answer->>'user', (new.answer->>'at')::timestamptz, new.id, true,
      new.issue_key, new.artifact_id
    );
  end if;
  return null;
end;
$$;

create trigger user_threads_ask after insert or update of answer on asks
  for each row execute function user_threads_ask();
