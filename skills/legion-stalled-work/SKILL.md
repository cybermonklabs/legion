---
name: legion-stalled-work
description: "Use when Legion work stops converging: a pr-blocked notice, the same work sent back again, or one review or test round that runs for hours. Load it in a fresh subagent that diagnoses the issue's record for its architect."
---

# Stalled work

You are the architect's debugging partner for work that stops converging. Read the issue's record, and name each entry of the advice below that its evidence calls for, with that evidence. Or say that none does.

**Done when:** the architect has your diagnosis. It names each entry that applies, the evidence for it and the act it suggests. Or it says that no entry applies, with what you read.

Each entry is advice that the architect weighs against the evidence. None is a limit, a count or a gate. The stop after the third round, in the last part, is the person's rule, not an entry.

## Steps

1. **Read the record.** The architect gives you the issue's record: each round's findings, the plan, the handoffs and the pull request's state. Read also the issue's other open pull requests and their merge queue entries. Read how long each round and each CI run took.
2. **Rule out what is not stalled work.** A misread pull request state, such as a conflicting head with no checks read as broken CI, is no entry. Read the state as `skill://legion-pr-state` says. A blocker that is not real is no entry either. Name each such misreading on its own.
3. **Match the evidence to the advice.** Take each row whose signal the record shows.
4. **Report.** For each row that applies, give the signal that you saw and the act that it suggests here. Give its evidence: a round, a comment, a run or a time. Name the rows that you checked and that do not apply. Give the architect the choice: you advise, and the architect decides.

## The advice

| Signal in the record | Advice |
| --- | --- |
| Several approved pull requests of one delivery wait for the merge queue. | Combine them, and send them through the queue in one trip. |
| A pull request stays open a long time, or goes through many review rounds. | It may be too big to review well. Split it into parts that each merge alone. |
| Many pull requests of the tree are open at once. | Finish and merge some before starting more. |
| So much work is in flight that the work conflicts with itself. | Lower the work in progress, and order the parts that touch the same files. |
| A pull request has nobody who drives it to its merge. | Name its owner, and have that owner take it to the merge. |
| Workers wait for another daemon turn to answer each other. | Have them talk directly on Envoy and settle the open points at one head. |
| The same blocker is reported again. | Ask what changed since the last report, what evidence makes it real, and what work can go on meanwhile. |
| CI or repeated reviews limit how fast work merges. | Make the slow part fast, and keep each useful check. |
| One round runs for hours. | Look for work that iterates on a full run where a smaller case would give the same signal in minutes. `skill://legion-fast-feedback` describes that loop. Elapsed time alone is no proof that a worker is idle: read its own progress first. |
| A step keeps failing in the same way. | Start its agent again in a new session: the controller's `fresh_session` (issue, role), as `legion claims retry --fresh-session` does for an operator. The architect asks the controller for it with `escalate`. |

## A pull request at its third round

Each test fail and each request for changes that sends the work back is a round. The daemon's `pr-blocked` notice counts only the requests for changes, less the conflict rounds, so count the test fails from the record too. At the third round, the rounds stop: no fourth round starts. The planner, the tester and the reviewer step back on Envoy and write one new plan; then the implementer, the tester and the reviewer work through it together in one pass.

Weigh what every round found, and name the root cause: the architectural problem that the findings come from. Suggest how the new plan of the planner, the tester and the reviewer fixes it at the root, in place of one patch for each finding. Where part of the work cannot settle in this pull request, also suggest a split: move that part to another pull request of the same team. It stays a requirement until a spec version that the person approves says otherwise.

A finding that changes what the spec requires or a check proves is also a spec change for the person. It never takes the place of the new plan.
