-- 0096_user_threads_asks_trigger.up.sql
-- replaces: 0096_user_threads_asks_trigger.up.sql sha256:2a27450c0f497c9eea80145e8273084ba12e1078d453fd8bfe502b2cc6e63fc4
-- LEGION-687: an ask a person asked, and one they answered, are threads they wrote in. Asking
-- gives the asker a row read through the ask. Answering (the answer route, a change of answer, and
-- settlement's restoration of a retracted ask) is a write like a reply: it moves the answerer's
-- read mark to the answer's own time and makes every other participant's row unread, the asker's
-- among them, naming the ask itself as the write, which the page reads as its answer. Its own
-- migration, so the transaction holds asks' lock alone (0075's precedent).
--
-- Migrations `0095_user_threads` through `0099_user_threads_catch_up` build `user_threads`, the
-- table behind the Inbox's Reply rows. Migrations `20261105093500` through `20261105093503` add
-- its dismissal mark and two indexes: `user_threads_inbox`, which the Inbox list reads, and
-- `user_threads_dismissed`. The Dismissed view reads `user_threads_dismissed_covering`
-- (`20261221120305`), which has the key and predicate of `user_threads_dismissed`. Each trigger
-- has its own migration. The trigger's `SHARE ROW EXCLUSIVE` lock makes writes to its table wait;
-- reads do not. The `asks` trigger is `insert or update of answer`.
--
-- replaces: 0096_user_threads_asks_trigger.up.sql sha256:f6ecf3b860ea7c3afdc14082216c9eb44e9d8b552b346cbd6530a681aa4025e9
-- replaces: 0096_user_threads_asks_trigger.up.sql sha256:62be94dd4a821c3242c67392c5f1cc4738c99fe0d71d658cb3b7733540ade3ba
-- `0095`–`0097` create functions and triggers and refuse or rewrite
-- no row, and `0098` and `0099` write only the table `0095` creates.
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
