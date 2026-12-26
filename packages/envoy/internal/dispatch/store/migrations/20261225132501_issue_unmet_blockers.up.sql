-- issue_unmet_blockers is Dispatch's one rule for an issue's unmet blockers. It takes the issue's
-- blocked_by targets as an object from each target's key to its status, and answers the keys of the
-- targets whose status is not done, sorted, or '{}' when there is none. Only done meets a blocker:
-- a blocker closed without reaching done, as a child cancelled without delivery is, still blocks.
-- An issue is eligible exactly when the answer is empty.
--
-- Each read and event that carries unmet_blockers or eligible calls it: the issue reads, the rows of
-- the issue list and of a priority's list, the workflow read's admission, the issue events and
-- issue.eligibility_changed.
-- store.IssueUnmetBlockersOf writes the call for one issue; a list reads the statuses of its page's
-- blockers once and calls it for each listed issue that has blockers.
--
-- It reads no table, so its caller reads the blockers and their statuses. A read at a past time
-- reads issues and issue_links through its cut's shadows (internal/dispatch/asof), which a function
-- body does not see: a function that read the tables itself would answer the present at every cut.
create function issue_unmet_blockers(blocker_statuses jsonb)
returns text[] language sql immutable parallel safe as $$
  select coalesce(array_agg(blocker.key order by blocker.key), '{}')
  from jsonb_each_text(blocker_statuses) as blocker(key, status)
  where blocker.status <> 'done'
$$;
