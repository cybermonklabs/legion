-- 20261218171504_issues_agent_activity.up.sql
--
-- Keeps 20261218171501's agent_activity in step with issues.closed_at (dispatch://INFRA-7293):
-- an open ask on an issue counts only while its issue's closed_at is null, so a close and a
-- reopen move the count of every session that holds an open ask on that issue, though no ask row
-- changes. The issue patch writes closed_at (api/issue_patch.go), in this build and in the release
-- before it, beside the withdrawals a close makes; its update of closed_at alone, which leaves the
-- asks open on a closed issue, moves the counts all the same.
--
-- The two triggers fire only where closed_at turns from null to a time or back, not where a close
-- stamps it again. The immediate one owes a count to each session with an open ask on the issue
-- as its statement sees them (agent_activity_owe), and the deferred one settles them at the
-- commit, as 20261218171502's do: an ask the same transaction opens or withdraws is its own
-- trigger's. An ask that becomes open on the issue in a transaction beside the close is still
-- counted, since 20261218171503's trigger takes the issue's row for share from the ask's statement
-- to its commit: where the close's update comes second, it waits for that ask to commit, and its
-- trigger, a statement after the wait, sees it; where the ask comes second, it waits for the close
-- to commit, and its own count is made with the close committed.
--
-- A function and two triggers alone, in a migration of their own, as 20261218171502's are: create
-- trigger takes SHARE ROW EXCLUSIVE on issues and reads none of its rows.
create function agent_activity_issue_closed_owed() returns trigger language plpgsql as $$
begin
  perform agent_activity_owe(a.author->>'id', true, null)
     from asks a
    where a.issue_key = new.key and a.state = 'open' and a.author->>'kind' = 'session';
  return null;
end;
$$;

create trigger agent_activity_issue_closed_owed after update of closed_at on issues
  for each row when ((old.closed_at is null) <> (new.closed_at is null))
  execute function agent_activity_issue_closed_owed();

create constraint trigger agent_activity_issue_closed_settled after update of closed_at on issues
  deferrable initially deferred
  for each row when ((old.closed_at is null) <> (new.closed_at is null))
  execute function kept_values_settle();
