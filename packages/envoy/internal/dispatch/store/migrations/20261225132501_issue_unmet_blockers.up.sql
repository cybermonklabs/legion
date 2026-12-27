-- replaces: 20261225132501_issue_unmet_blockers.up.sql sha256:dc5c733b5e84e99cd4c4335b0330bb322a7b978f9ecc12619848a149904a7432
-- replaces: 20261225132501_issue_unmet_blockers.up.sql sha256:3ec078c132d99ba7dda966037d59edacb05827553befe4fdbc21e9fd742d21d4
-- replaces: 20261225132501_issue_unmet_blockers.up.sql sha256:fc95896d1b56a7eeb10b05f470624b6c1c49eacae84384338fd65ac45f85b83f
-- issue_unmet_blockers is Dispatch's one rule for an issue's unmet blockers. It takes the issue's
-- blocked_by targets as an object from each target's key to the fact of that target, and answers
-- the keys of the targets it leaves unmet, sorted, or '{}' when there is none. An issue is
-- eligible exactly when the answer is empty.
--
-- A blocker is met when its planned protected integrations all qualify, even while its issue is
-- open (R40): every pull request Dispatch attributes to it that is not a merge into another base
-- (integrations) merged into the protected base of its repository (qualified), it has at least
-- one such integration, and no task of its selected plan has yet to run (owed). An open pull
-- request and an attribution Dispatch has not finished are integrations that have not qualified,
-- so each still blocks (R51); a child cancelled without delivery has none that qualified and
-- blocks too. A merge into an intermediate base is no delivery (R51) and no planned integration
-- either: counted, it could never qualify, and an issue that ever merged into an integration
-- branch would block for ever.
--
-- A blocker with no planned integration takes a verified close, and so does one the issue it
-- blocks delegates, as its own child: both are met only by a close Dispatch recorded as verified
-- (R22, R40). A close recorded ordinary or cancelled verified nothing, so it meets no waiter, and
-- a close with no recorded disposition is one from before the cutover, which meets as done alone
-- did. A read at a cut answers by that legacy condition throughout: the shadows of the delivery
-- evidence hold no row at any cut, and a close of that time carries no disposition
-- (internal/dispatch/asof).
--
-- The fact of a target: status, close, delegated, integrations, qualified, owed
-- (store.IssueBlockerFact).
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
  where not ((fact->>'status') = 'done' and coalesce(fact->>'close', 'verified') = 'verified')
    and not (
      not coalesce((fact->>'delegated')::boolean, false)
      and coalesce((fact->>'integrations')::bigint, 0) > 0
      and coalesce((fact->>'qualified')::bigint, 0) = coalesce((fact->>'integrations')::bigint, 0)
      and coalesce((fact->>'owed')::bigint, 0) = 0
    )
$$;
