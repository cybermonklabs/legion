---
name: legion-stalled-work
description: "Use when Legion work stops converging: a pr-blocked notice, the same work sent back again, or one review or test round that runs for hours. Load it in a fresh subagent that diagnoses the issue's record for its architect."
---

# Stalled work

You are the architect's debugging partner for work that stops converging. Read the issue's record, and name each entry of the advice below that its evidence calls for, with that evidence. Or say that none does.

**Done when:** the architect has your diagnosis: each entry that applies, the evidence for it and the act it suggests, or the statement that no entry applies, with what you read.

Each entry is advice that the architect weighs against the evidence. None is a limit, a count or a gate.

## Steps

1. **Read the record.** The architect gives you the issue's record: each round's findings, the plan, the handoffs and the pull request's state. Read also the issue's other open pull requests, their merge queue entries, and how long each round and each CI run took.
2. **Rule out what is not stalled work.** A misread pull request state, such as a conflicting head with no checks read as broken CI, is no entry: read the state as `skill://legion-pr-state` says. A blocker that is not real is no entry either. Name each such misreading on its own.
3. **Match the evidence to the advice.** Take each row whose signal the record shows.
4. **Report.** For each row that applies, give the signal that you saw, its evidence (a round, a comment, a run or a time), and the act that it suggests here. Name the rows that you checked and that do not apply. Give the architect the choice: you advise, and the architect decides.

## The advice

| Signal in the record | Advice |
| --- | --- |
| Several approved pull requests of one delivery wait for the merge queue. | Combine them, and send them through the queue in one trip. |
| A pull request stays open a long time, or goes through many review rounds. | It may be too big to review well. Split it into parts that each merge alone. |
| Many pull requests of the tree are open at once. | Finish and merge some before starting more. |
| So much work is in flight that the work conflicts with itself. | Lower the work in progress, and order the parts that touch the same files. |
| A pull request has nobody who drives it to its merge. | Name its owner, and have that owner take it to the merge. |
| Workers wait for another daemon turn to answer each other. | Have them talk directly on Envoy and settle the open points at one head. |
| Three rounds sent the work back. | The planner and the tester revise the plan so that it answers every finding. Then the implementer, the tester and the reviewer finish it together, in place of another round. |
| The same blocker is reported again. | Ask what changed since the last report, what evidence makes it real, and what work can go on meanwhile. |
| CI or repeated reviews limit how fast work merges. | Make the slow part fast, and keep each useful check. |
| One round runs for hours. | Look for work that iterates on a full run where a smaller case would give the same signal in minutes: the fast feedback loop of `skill://legion-fast-feedback`. Elapsed time alone is no proof that a worker is idle: read its own progress first. |

## A pull request at its round cap

A `pr-blocked` notice means that the counted review rounds reached the cap. Requests for changes count, and conflict rounds do not. Weigh what every counted round found, and suggest one of three choices:

- **Narrow:** the change is sound, but each round finds more around it. Name the findings that the next round must answer, and drop no requirement. A correctness finding, or a clear fix in a file that the change touches, stays in this pull request.
- **Split:** part of the work cannot settle here. Move that part to another pull request of the same team, and keep it a requirement until a spec version that the person approves says otherwise.
- **Accept the rounds:** each round found less than the one before, and the last found no defect in the change itself.

A finding that changes what the spec requires, or what a check proves, is also a spec change for the person. It never takes the place of the choice.

## New advice

A retro that finds advice of the same kind, generic and not tied to one issue, proposes it as a row of this table in its learnings. State the advice, never the incident behind it.
