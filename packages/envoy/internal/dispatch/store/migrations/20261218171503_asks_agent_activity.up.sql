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
-- A count moves only where an ask is or was an open ask of a session, so each row trigger fires
-- only then, and counts the old and the new author again (agent_activity_refresh). Each is a
-- constraint trigger deferred to the commit, as 20261218171502's are, for the same reason.
-- A write that leaves the state, the author and the issue as they were (the asked-of write, a
-- rewording, the graph backfill's marking) fires none.
--
-- An open ask on an issue counts only while the issue is open, and 20261218171504's trigger
-- counts its issue's askers again when it closes or reopens, from the asks its commit sees. An
-- ask that becomes open on that issue in a transaction committing beside the close would be seen
-- by neither count: the issue's trigger reads the asks before that ask commits, and the ask's
-- reads the issue before the close commits. So the ask's trigger first takes its issue's row for
-- share, which a close's update of closed_at holds until it commits: whichever commits second
-- counts with the other committed. Every route that writes an ask appends its event on the issue
-- and so holds the issue's row already; the lock is what holds a bare statement to the same.
--
-- A truncate fires no row trigger: its statement trigger counts again every session whose row
-- holds an open ask, from what is left.
--
-- Functions and triggers alone, in a migration of their own, as 20261218171502's are: create
-- trigger takes SHARE ROW EXCLUSIVE on asks and reads none of its rows.
create function agent_activity_asks() returns trigger language plpgsql as $$
begin
  if tg_op <> 'DELETE' then
    if new.state = 'open' and new.issue_key is not null then
      perform 1 from issues where key = new.issue_key for share;
    end if;
  end if;
  if tg_op = 'INSERT' then
    perform agent_activity_refresh(array[new.author->>'id']);
  elsif tg_op = 'DELETE' then
    perform agent_activity_refresh(array[old.author->>'id']);
  else
    perform agent_activity_refresh(array[
      case when old.author->>'kind' = 'session' then old.author->>'id' end,
      case when new.author->>'kind' = 'session' then new.author->>'id' end]);
  end if;
  return null;
end;
$$;

create function agent_activity_asks_truncated() returns trigger language plpgsql as $$
begin
  perform agent_activity_refresh(array(select session_id from agent_activity where open_asks <> 0));
  return null;
end;
$$;

create constraint trigger agent_activity_ask_opened after insert on asks
  deferrable initially deferred
  for each row when (new.author->>'kind' = 'session' and new.state = 'open')
  execute function agent_activity_asks();

create constraint trigger agent_activity_ask_changed after update of state, author, issue_key on asks
  deferrable initially deferred
  for each row when (((old.author->>'kind' = 'session' and old.state = 'open')
                      or (new.author->>'kind' = 'session' and new.state = 'open'))
                     and (old.state, old.author, old.issue_key) is distinct from (new.state, new.author, new.issue_key))
  execute function agent_activity_asks();

create constraint trigger agent_activity_ask_deleted after delete on asks
  deferrable initially deferred
  for each row when (old.author->>'kind' = 'session' and old.state = 'open')
  execute function agent_activity_asks();

create trigger agent_activity_asks_truncated after truncate on asks
  for each statement execute function agent_activity_asks_truncated();
