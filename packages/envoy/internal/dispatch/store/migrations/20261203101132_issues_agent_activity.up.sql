-- 20261203101132_issues_agent_activity.up.sql
--
-- Keeps 20261203100856's agent_activity in step with issues.closed_at (dispatch://INFRA-7293):
-- an open ask on an issue counts only while its issue's closed_at is null, so a close and a
-- reopen move the count of every session that holds an open ask on that issue, though no ask row
-- changes. The issue patch writes closed_at (api/issue_patch.go), in this build and in the release
-- before it, beside the withdrawals a close makes; its update of closed_at alone, which leaves the
-- asks open on a closed issue, moves the counts all the same.
--
-- The trigger fires only where closed_at turns from null to a time or back, not where a close
-- stamps it again, and counts again each session with an open ask on the issue as its commit sees
-- them (agent_activity_refresh): an ask the same transaction withdrew is its own trigger's. A
-- constraint trigger deferred to the commit, as 20261203101021's are. An ask that becomes open on
-- the issue in a transaction beside the close is 20261203101053's to count, which waits for the
-- close's row lock on the issue first.
--
-- A function and a trigger alone, in a migration of their own, as 20261203101021's are: create
-- trigger takes SHARE ROW EXCLUSIVE on issues and reads none of its rows.
create function agent_activity_issue_closed() returns trigger language plpgsql as $$
begin
  perform agent_activity_refresh(array(
    select a.author->>'id'
      from asks a
     where a.issue_key = new.key and a.state = 'open' and a.author->>'kind' = 'session'));
  return null;
end;
$$;

create constraint trigger agent_activity_issue_closed after update of closed_at on issues
  deferrable initially deferred
  for each row when ((old.closed_at is null) <> (new.closed_at is null))
  execute function agent_activity_issue_closed();
