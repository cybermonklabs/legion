-- 20261223201207_messages_user_agent_unread.up.sql
--
-- Keeps 20261223201206's user_agent_unread in step with messages: each
-- reply inserted, whoever wrote it, each update of created_at, author, in_reply_to, target or
-- issue_key, each delete, and a truncate, whose statement trigger takes priority_members_lock
-- before it clears the table, as kept_values_settle does before its first kept row
-- (20261223201201).
-- Triggers rather than writes in Go handlers for 20261223201202's reason: pods of the release
-- before this one write messages during a rolling deploy, the end-to-end seed updates created_at
-- and deletes messages directly, and tests insert rows in bare SQL.
--
-- Each row write fires two triggers on one condition, as 20261223201202's do: the immediate one
-- records what the row owes in the transaction's owed sets (kept_values_owed_ready), and the one
-- deferred to the commit settles them (kept_values_settle), so its guards and kept rows are taken
-- after every lock the transaction's statements took, and a statement that writes many rows of
-- one thread owes it one count. A row owes:
--
--   - for an update or a delete, the pair its old row counted for, resolved at the statement
--     (user_agent_unread_pair_of);
--   - seeds (user_agent_unread_owe_seed), messages whose roots the settle resolves afresh, guards
--     and counts: an inserted reply's parent, and the inserted reply's own id as a publication;
--     an updated message itself; and for a change of
--     in_reply_to, author, target or issue_key, or a delete, the old and new parents too, so the
--     settle counts the pairs those chains reach when it runs, even where another transaction moved
--     or retargeted them after the statement;
--   - for such a change or a delete, the message itself as a seed of the old view, and its first
--     old parent, saved in user_agent_unread_parents, through which the settle climbs to the root
--     or cycle the message's chain reached before the transaction (kept_values_settle says why); a
--     later change of the same message keeps the first (`on conflict do nothing`);
--   - for an inserted reply, its id marked inserted in user_agent_unread_parents, which ends an
--     old-view climb there.
--
-- A reply's insert, and an update of created_at alone, take their guards shared; a change of
-- in_reply_to, author, target or issue_key, and a delete, take theirs exclusive. A reply's insert
-- also guards its own id shared, so a read by id of it, which takes that id's guard exclusive
-- while the message is not there, never settles without seeing it, nor it without the read. A
-- root's insert fires neither trigger: it moves no count, and no other transaction can see it to
-- write under it before it commits. So it is never marked inserted, and a root this transaction
-- inserts and then changes climbs in the old view to itself: one more exclusive guard than its
-- chain needs, never one fewer, and the guard of its own id that such a read needs where the change
-- makes it a reply.
--
-- Every delete fires, whatever the message: in_reply_to's foreign key (0013, no action) lets a
-- message go only with its descendants or once they are moved, and the settle climbs in the old
-- view through each message the transaction deleted by its saved old parent. A root that counts
-- for no pair, such as an issue thread's, saves one too: a reply moved off it in the same
-- transaction climbs through it, and without the saved row the climb would end at no root and
-- guard nothing, while a writer under that reply resolves the root from the committed chain.
--
-- Functions and triggers alone, in a migration of their own, so its transaction locks messages
-- alone: create trigger takes SHARE ROW EXCLUSIVE on messages under pgmigrate.LockTimeout and
-- reads none of its rows.
create function user_agent_unread_messages_owed() returns trigger language plpgsql as $$
declare
  v_moved boolean;
begin
  perform public.kept_values_owed_ready();
  if tg_op = 'INSERT' then
    insert into pg_temp.user_agent_unread_parents (node, parent, inserted) values (new.id, null, true)
      on conflict (node) do nothing;
    perform public.user_agent_unread_owe_seed(new.in_reply_to, '', false, false);
    perform public.user_agent_unread_owe_seed(new.id, '', false, true);
    return null;
  end if;
  if tg_op = 'DELETE' then
    v_moved := true;
  else
    v_moved := (old.author, old.in_reply_to, old.target, old.issue_key)
               is distinct from (new.author, new.in_reply_to, new.target, new.issue_key);
  end if;
  perform public.user_agent_unread_owe(pair.login, pair.session_id)
     from public.user_agent_unread_pair_of(old.in_reply_to, old.issue_key, old.target, old.author) pair;
  if v_moved then
    insert into pg_temp.user_agent_unread_parents (node, parent, inserted) values (old.id, old.in_reply_to, false)
      on conflict (node) do nothing;
    perform public.user_agent_unread_owe_seed(old.id, '', true, true);
    perform public.user_agent_unread_owe_seed(old.in_reply_to, '', true, false);
  end if;
  if tg_op = 'UPDATE' then
    perform public.user_agent_unread_owe_seed(new.id, '', v_moved, false);
    if v_moved then
      perform public.user_agent_unread_owe_seed(new.in_reply_to, '', true, false);
    end if;
  end if;
  return null;
end;
$$;

create function user_agent_unread_messages_truncated() returns trigger language plpgsql as $$
begin
  perform public.priority_members_lock_shared();
  delete from public.user_agent_unread;
  return null;
end;
$$;

create trigger user_agent_unread_message_inserted_owed after insert on messages
  for each row when (new.in_reply_to is not null)
  execute function user_agent_unread_messages_owed();

create constraint trigger user_agent_unread_message_inserted_settled after insert on messages
  deferrable initially deferred
  for each row when (new.in_reply_to is not null)
  execute function kept_values_settle();

create trigger user_agent_unread_message_updated_owed after update of created_at, author, in_reply_to, target, issue_key on messages
  for each row when ((old.created_at, old.author, old.in_reply_to, old.target, old.issue_key)
                     is distinct from (new.created_at, new.author, new.in_reply_to, new.target, new.issue_key))
  execute function user_agent_unread_messages_owed();

create constraint trigger user_agent_unread_message_updated_settled after update of created_at, author, in_reply_to, target, issue_key on messages
  deferrable initially deferred
  for each row when ((old.created_at, old.author, old.in_reply_to, old.target, old.issue_key)
                     is distinct from (new.created_at, new.author, new.in_reply_to, new.target, new.issue_key))
  execute function kept_values_settle();

create trigger user_agent_unread_message_deleted_owed after delete on messages
  for each row execute function user_agent_unread_messages_owed();

create constraint trigger user_agent_unread_message_deleted_settled after delete on messages
  deferrable initially deferred
  for each row execute function kept_values_settle();

create trigger user_agent_unread_messages_truncated after truncate on messages
  for each statement execute function user_agent_unread_messages_truncated();
