-- 20261218171503_asks_agent_activity.up.sql
--
-- Keeps 20261218171501's agent_activity in step with asks (dispatch://INFRA-7293): each ask a
-- session opens, each change of an ask's state, author or issue that can move a session's count
-- of open asks, each delete and a truncate. Every writer of an ask is one of them: the ask route
-- (api/asks.go), approvals (api/reviews.go), document-block asks (docs/ask_blocks.go), the
-- settle, withdraw, restore and catch-up writes (asks/settle.go), of this build and of the
-- release before it while a release rolls, and the bare statements of the end-to-end seed and of
-- tests. Triggers rather than writes in those paths for 20261218171502's reason.
--
-- A count moves only where an ask is or was an open ask of a session, so each row's two triggers
-- fire only then, as 20261218171502's do: the immediate one owes the old and the new author a
-- count (agent_activity_owe), and the deferred one settles it at the commit. A write that leaves
-- the state, the author and the issue as they were (the asked-of write, a rewording, the graph
-- backfill's marking) fires neither.
--
-- An open ask on an issue counts only while the issue is open, and 20261218171504's trigger owes
-- its issue's askers a count when it closes or reopens, from the asks its statement sees. An ask
-- that becomes open on that issue in a transaction beside the close would be seen by neither
-- count: the issue's trigger reads the asks before that ask commits, and the ask's count reads the
-- issue before the close commits. So the ask's immediate trigger first takes its issue's row for
-- share, which it holds from its statement to the commit, and which a close's update of closed_at
-- waits for and then holds until it commits: whichever of the two takes the row second waits for
-- the other to commit, so an ask that waits is counted with the close committed, and a close that
-- waits reads the asks, in its trigger after the wait, with the ask committed. Every route that
-- writes an ask appends its event on the issue and so holds the issue's row already; the lock is
-- what holds a bare statement to the same.
--
-- A truncate fires no row trigger: its statement trigger counts again every session whose row
-- holds an open ask, from what is left, after it takes priority_members_lock, as 20261218171502's
-- does.
--
-- Functions and triggers alone, in a migration of their own, as 20261218171502's are: create
-- trigger takes SHARE ROW EXCLUSIVE on asks and reads none of its rows.
create function agent_activity_asks_owed() returns trigger language plpgsql as $$
begin
  if tg_op <> 'DELETE' then
    if new.state = 'open' and new.issue_key is not null then
      perform 1 from issues where key = new.issue_key for share;
    end if;
  end if;
  if tg_op = 'INSERT' then
    perform agent_activity_owe(new.author->>'id', true);
  elsif tg_op = 'DELETE' then
    perform agent_activity_owe(old.author->>'id', true);
  else
    perform agent_activity_owe(case when old.author->>'kind' = 'session' then old.author->>'id' end, true);
    perform agent_activity_owe(case when new.author->>'kind' = 'session' then new.author->>'id' end, true);
  end if;
  return null;
end;
$$;

create function agent_activity_asks_truncated() returns trigger language plpgsql as $$
begin
  perform public.priority_members_lock_shared();
  perform agent_activity_refresh(array(select session_id from agent_activity where open_asks <> 0));
  return null;
end;
$$;

create trigger agent_activity_ask_opened_owed after insert on asks
  for each row when (new.author->>'kind' = 'session' and new.state = 'open')
  execute function agent_activity_asks_owed();

create constraint trigger agent_activity_ask_opened_settled after insert on asks
  deferrable initially deferred
  for each row when (new.author->>'kind' = 'session' and new.state = 'open')
  execute function kept_values_settle();

create trigger agent_activity_ask_changed_owed after update of state, author, issue_key on asks
  for each row when (((old.author->>'kind' = 'session' and old.state = 'open')
                      or (new.author->>'kind' = 'session' and new.state = 'open'))
                     and (old.state, old.author, old.issue_key) is distinct from (new.state, new.author, new.issue_key))
  execute function agent_activity_asks_owed();

create constraint trigger agent_activity_ask_changed_settled after update of state, author, issue_key on asks
  deferrable initially deferred
  for each row when (((old.author->>'kind' = 'session' and old.state = 'open')
                      or (new.author->>'kind' = 'session' and new.state = 'open'))
                     and (old.state, old.author, old.issue_key) is distinct from (new.state, new.author, new.issue_key))
  execute function kept_values_settle();

create trigger agent_activity_ask_deleted_owed after delete on asks
  for each row when (old.author->>'kind' = 'session' and old.state = 'open')
  execute function agent_activity_asks_owed();

create constraint trigger agent_activity_ask_deleted_settled after delete on asks
  deferrable initially deferred
  for each row when (old.author->>'kind' = 'session' and old.state = 'open')
  execute function kept_values_settle();

create trigger agent_activity_asks_truncated after truncate on asks
  for each statement execute function agent_activity_asks_truncated();
