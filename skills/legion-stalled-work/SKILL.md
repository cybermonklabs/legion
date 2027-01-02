---
name: legion-stalled-work
description: "Use when Legion returns the same work more than once or a review or test round runs for hours. Give a fresh, shell-capable subagent a read-only assignment to diagnose the issue for its architect."
metadata:
  plugins: pi-legion
---

# Stalled work

Diagnose stalled work from the issue's record and give the architect the evidence and possible remedies.

**Done when:** The architect has a read-only diagnosis that accounts for every row of advice.
If nothing matches, say what you read and that none applies.

The advice sets no limit, count or gate.
[The third-round rule](#a-pull-request-at-its-third-round) is the person's rule, not advice.

## Steps

1. **Read the record.** Take the architect's brief: each round's findings, the plan, the handoffs and the pull request's state.
   Verify the brief's facts against their sources.
   Read each other open pull request on the issue, its changed files and merge queue entry.
   For the advice about many open pull requests, check the root issue and its descendants.
   Read the durations of each round and CI run.

2. **Separate misreadings from stalls.** List each mistaken reading of a pull request or supposed blocker separately from the advice.

3. **Match the evidence.** Take every row whose signal the record shows.

4. **Report to the architect.** For each match, give the signal, the action it suggests here and the evidence: a round, a comment, a run or a time.
   List the rows you checked that do not match.
   Give advice; the architect decides what to do.

## The advice

| Signal in the record | Advice |
| --- | --- |
| Several approved pull requests for the same delivery await the merge queue. | Ask their merger agents to queue the pull requests together. |
| A pull request stays open a long time, or goes through many rounds. | Check whether it is too big to review well. Count the merge-train runs a proposed split into independently mergeable parts would need. Plan elements can share a pull request. |
| Many pull requests for the root issue and its descendants are open at once. | Finish and merge the next independently deployable change before starting more. Do not forecast a future pull request count. |
| Changes in progress conflict with each other. | Compare files changed by open pull requests before starting more work in parallel. Resolve or separate the conflicting edits first. Then sequence the work that still touches the same files. |
| No one owns a pull request through merge. | Assign an owner to get it merged. |
| Workers wait for the daemon to relay answers. | Have them talk directly on Envoy and resolve the open questions against the same commit. |
| A finding comes back after its repair. | Find why the repair failed. After the first or second return, change the approach that failed before starting another round. After the third return, take the finding into the joint repair below. |
| The same blocker is reported again. | Ask what changed since the last report and what evidence shows the blocker is real. Diagnose it and assign its repair before starting work outside the path to the goal. |
| A blocker on the path to the goal has no one fixing it, including a stuck P0 in that position. | Diagnose it and assign its repair before starting work outside the path to the goal. Ask the person only for a decision or access the team cannot provide. |
| An issue's local team needs to stop. | To stop a root, ask the project's controller or a person to move it to `backlog` in Dispatch. A proven managing architect can move an active child to `backlog`. A move to `backlog` preserves the plan's tasks. |
| An authored task is no longer needed. | Remove it from the next version of the selected task-form plan. Call `register_plan` with that version, and give the authored task ID and the reason in `cancellations`. The new version can have no tasks. If work the task produced, or a pull request bound to the task as its producer, has not reached the default branch, push a tag that keeps the work and add an entry to `archives`. Do this even before the task reports. A pull request the task only tests or reviews needs no entry. The entry holds the workflow task key, the repository, the tag and the exact commit. The tag must reach that commit and the current head of each such pull request. |
| Work waits for Legion to admit another issue. | Do the needed work in this pod or team within the person's approval and security boundaries. Coordinate overlapping files through Envoy. |
| CI or repeated reviews limit how fast work merges. | Make the slow part fast, and keep each useful check. |
| One round runs for hours. | Read the worker's progress before deciding it is idle. Look for a case that takes minutes and gives the same feedback as the full run. Use `skill://legion-fast-feedback` for that loop. |
| A step keeps failing in the same way. | The architect uses the `legion` tool's `escalate` to request a fresh session for the exact agent. The controller passes the agent token from `read_state` as `claim` to `fresh_session`. An operator can use `legion claims retry --fresh-session --claim <token>`. |

## A pull request at its third round

1. **Count the returns.** Count each round that ends with a changed result or a `fail` as one return: a test failure, a reviewer's `fail`, or a CI fix that commits a change. A CI fix that commits no change and whose checks all pass is no return.
   Use the recorded return count.
2. **Start no fourth round.** After the third return, the agents plan the next fix together, and each later return goes to that joint repair. Legion sets no limit on joint repair passes.
3. **Diagnose, then plan the repair.** First use `skill://legion-stalled-work/references/third-round.md` to find the root cause of the third round and identify any split or spec decision. Then the planner, tester and reviewer write one repair plan together on Envoy, with the architect in the planner's place when the plan has no planner step.
4. **Repair in one pass.** The implementer, tester and reviewer carry it out together in one pass. The tester and reviewer send each defect to the implementer as they find it, and it is fixed inside the pass.
   The pass ends when one commit has the tester's `pass`, the reviewer's `pass` and passing required checks, as “Three rounds, then a step back” in the pod prompt says.
