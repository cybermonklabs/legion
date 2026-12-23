---
name: legion-stalled-work
description: "Use when Legion work stops converging: the same work sent back again, or one review or test round that runs for hours. Load it in a fresh shell-capable subagent with a read-only assignment to diagnose the issue's record for its architect."
---

# Stalled work

Diagnose stalled work from the issue's record and give the architect the evidence and possible remedies.

**Done when:** The architect has a read-only diagnosis that accounts for every row of advice.
For each match, give the signal, its evidence and the action it suggests.
If nothing matches, say what you read and that none applies.

The architect weighs advice against the evidence; the advice sets no limit, count or gate.
[The third-round rule](#a-pull-request-at-its-third-round) is the person's rule, not advice.

## Steps

1. **Read the record.** Take the architect's brief: each round's findings, the plan, the handoffs and the pull request's state.
   Verify the brief's facts against their sources.
   Read each other open pull request on the issue, its changed files and merge queue entry.
   Read the durations of each round and CI run.
   Keep the investigation read-only.

2. **Separate misreadings from stalls.** List each misread pull request state and each blocker that is not real on its own, outside the advice.
   For example, a conflicting head with no checks does not mean CI broke.

3. **Match the evidence.** Take every row whose signal the record shows.
   For a pull request at its third round, use [the third-round rule](#a-pull-request-at-its-third-round) as well.

4. **Report to the architect.** For each match, give the signal, the action it suggests here and the evidence: a round, a comment, a run or a time.
   List the rows you checked that do not match.
   Give advice; the architect decides what to do.

## The advice

| Signal in the record | Advice |
| --- | --- |
| Several approved pull requests of one delivery wait for the merge queue. | Have their mergers enter the queue together. |
| A pull request stays open a long time, or goes through many rounds. | Check whether it is too big to review well. Count the merge-train trips before splitting it into independently mergeable parts. Plan elements can share a pull request. |
| Many pull requests of the tree are open at once. | Choose the next independently deployable change and finish it before starting more. Forecast no future pull request count. |
| So much work is in flight that the work conflicts with itself. | Compare the files changed by open pull requests before more parallel work. Fix or separate the shared hotspot first, then order work that still touches the same files. |
| A pull request has nobody driving it to merge. | Identify an owner and have that owner drive the pull request to merge. |
| Workers wait for another daemon turn to answer each other. | Have them talk directly on Envoy and settle the open points at one head. |
| A finding comes back after its repair. | Find why the repair failed, and change the method before another round. |
| The same blocker is reported again. | Ask what changed since the last report, and what evidence makes it real. Diagnose and staff its repair before off-path work starts. |
| A blocker on the path to the goal is unstaffed, including a stuck P0. | Diagnose it and assign its repair before off-path work. Ask the person only for a decision or access the team cannot provide. |
| Work is paused by stopping its task. | Have the project's controller pause the issue through backlog: a stopped task keeps any admission slot its phase keeps. An architect writes backlog or icebox on its own child only when a person asked for that move or as the first step of a restart. |
| Work waits for another issue's admission. | Do the needed work in this pod or team within the person's approval and security boundaries. Coordinate overlapping files through Envoy. |
| CI or repeated reviews limit how fast work merges. | Make the slow part fast, and keep each useful check. |
| One round runs for hours. | Read the worker's progress before deciding it is idle. Look for a full run whose feedback could come from a smaller case in minutes. Use `skill://legion-fast-feedback` for that loop. |
| A step keeps failing in the same way. | Start its agent in a new session with the controller's `fresh_session` (issue, role), the same action as `legion claims retry --fresh-session` for an operator. The architect asks the controller for it with `escalate`. |

## A pull request at its third round

Count each test failure and each request for changes that sends the work back as a round.
Count from the record; the daemon does not count rounds.

At the third round, stop the rounds before a fourth starts.
The planner, tester and reviewer step back on Envoy and write one new plan.
The implementer, tester and reviewer then work through it together in one pass.
When diagnosing that third round, read `skill://legion-stalled-work/references/third-round.md` for the root cause, any needed split and any decision the spec needs.
