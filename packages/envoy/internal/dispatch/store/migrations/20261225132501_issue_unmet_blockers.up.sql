-- replaces: 20261225132501_issue_unmet_blockers.up.sql sha256:dc5c733b5e84e99cd4c4335b0330bb322a7b978f9ecc12619848a149904a7432
-- issue_unmet_blockers is Dispatch's one rule for an issue's unmet blockers. It takes the issue's
-- blocked_by targets as an object from each target's key to the fact of that target, and answers
-- the keys of the targets it leaves unmet, sorted, or '{}' when there is none. An issue is
-- eligible exactly when the answer is empty.
--
-- A blocker is met when its planned protected integrations all qualify, even while its issue is
-- open (R40): every pull request Dispatch attributes to it (integrations) merged into the
-- protected base of its repository (qualified), it has at least one such integration, and its plan
-- owes no task that has yet to run (owed). An open pull request, an attribution Dispatch has not
-- finished and a merge into an intermediate base are integrations that have not qualified, so each
-- still blocks (R51); a child cancelled without delivery has none that qualified and blocks too.
--
-- A blocker with no planned integration takes a verified close, and so does one the issue it
-- blocks delegates, as its own child: both are met only at done. Done meets any blocker, as it did
-- before R40's protected delivery, which is what a read at a cut answers by: the shadows of the
-- delivery evidence hold no row at any cut (internal/dispatch/asof).
--
-- The fact of a target: status, delegated, integrations, qualified, owed (store.IssueBlockerFact).
-- Each read and event that carries unmet_blockers or eligible calls it: the issue reads, the rows
-- of the issue list and of a priority's list, the workflow read's admission, the issue events,
-- issue.eligibility_changed and the delivery rank.
-- store.IssueUnmetBlockersOf writes the call for one issue; a list reads the facts of its page's
-- blockers once and calls it for each listed issue that has blockers.
--
-- It reads no table, so its caller reads the blockers and their facts. A read at a past time
-- reads issues and issue_links through its cut's shadows (internal/dispatch/asof), which a function
-- body does not see: a function that read the tables itself would answer the present at every cut.
create or replace function issue_unmet_blockers(blocker_facts jsonb)
returns text[] language sql immutable parallel safe as $$
  select coalesce(array_agg(blocker.key order by blocker.key), '{}')
  from jsonb_each(blocker_facts) as blocker(key, fact)
  where (fact->>'status') is distinct from 'done'
    and not (
      not coalesce((fact->>'delegated')::boolean, false)
      and coalesce((fact->>'integrations')::bigint, 0) > 0
      and coalesce((fact->>'qualified')::bigint, 0) = coalesce((fact->>'integrations')::bigint, 0)
      and coalesce((fact->>'owed')::bigint, 0) = 0
    )
$$;
