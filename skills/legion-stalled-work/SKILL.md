---
name: legion-stalled-work
description: "Use when Legion work stops converging: a pr-blocked notice, the same work sent back again, or one review or test round that runs for hours. Load it in a fresh shell-capable subagent with a read-only assignment to diagnose the issue's record for its architect."
---

# Stalled work

You are the architect's debugging partner for work that stops converging. Read the issue's record, and name each entry of the advice below that its evidence calls for, with that evidence. Or say that none does.

**Done when:** the architect has your diagnosis. It names each entry that applies, the evidence for it and the act it suggests. Or it says that no entry applies, with what you read.

Each entry is advice that the architect weighs against the evidence. None is a limit, a count or a gate.

## Steps

1. **Read the record.** The architect gives you the issue's record: each round's findings, the plan, the handoffs and the pull request's state. Verify facts in that brief against their sources. Read also the issue's other open pull requests, their changed files and their merge queue entries. Read how long each round and each CI run took. Keep the investigation read-only.
2. **Rule out what is not stalled work.** A misread pull request state, such as a conflicting head with no checks read as broken CI, is no entry. Read the state as `skill://legion-pr-state` says. A blocker that is not real is no entry either. Name each such misreading on its own.
3. **Match the evidence to the advice.** Take each row whose signal the record shows.
4. **Report.** For each row that applies, give the signal that you saw and the act that it suggests here. Give its evidence: a round, a comment, a run or a time. Name the rows that you checked and that do not apply. Give the architect the choice: you advise, and the architect decides.

## The advice

| Signal in the record | Advice |
| --- | --- |
| Several approved pull requests of one delivery wait for the merge queue. | Coordinate their mergers for one supported queue trip. Wait for no future work to fill a batch. Each merger acts only on its authorized pull requests. |
| A pull request stays open a long time, or goes through many review rounds. | Check whether it is too big to review well. Count the merge-train trips before splitting it into independently mergeable parts. A plan element need not become a separate pull request. |
| Many pull requests of the tree are open at once. | Choose the next independently deployable change and finish it before starting more. Forecast no future pull request count. |
| So much work is in flight that the work conflicts with itself. | Compare the files changed by open pull requests before more parallel work. Fix or separate the shared hotspot first, then order work that still touches the same files. |
| A pull request has nobody who drives it to its merge. | Name its owner, and have that owner take it to the merge. |
| Workers wait for another daemon turn to answer each other. | Have them talk directly on Envoy and settle the open points at one head. |
| About three testing or review returns, or a repeated finding after repair. | Have the planner, tester, reviewer and implementer agree one root-cause plan and finish together at one head. Count test returns from the record, without waiting for an engine review-round notice. |
| The same blocker is reported again. | Ask what changed since the last report, and what evidence makes it real. Diagnose and staff its repair before off-path work starts. |
| A blocker on the path to the goal is unstaffed, including a stuck P0. | Diagnose it and assign its repair before off-path work. Ask the person only for a decision or access the team cannot provide. |
| Work is paused by stopping its task. | A stopped task keeps any admission slot that phase keeps. Pause through backlog instead: the project's controller moves the issue. An architect writes backlog or icebox on its own child only when a person asked for that move, or as the first step of a restart. |
| Work waits for another issue's admission. | Do the needed work in this pod or team within the person's approval and security boundaries. Coordinate overlapping files through Envoy. |
| CI or repeated reviews limit how fast work merges. | Make the slow part fast, and keep each useful check. |
| One round runs for hours. | Look for work that iterates on a full run where a smaller case would give the same signal in minutes. `skill://legion-fast-feedback` describes that loop. Elapsed time alone is no proof that a worker is idle: read its own progress first. |

## A pull request at its round cap

A `pr-blocked` notice means that counted review rounds reached the cap. Requests for changes count, and conflict rounds do not. Weigh what every counted round found. Advise one root-cause plan that the planner, tester, reviewer and implementer agree and finish together at one head, in place of another round. The plan can:

- **Narrow the repair:** name the findings that the repair must answer, and drop no requirement.
- **Split the delivery:** move an independently mergeable part to another pull request of the same team. Count the queue trips. Unfinished work stays required unless the person approves a changed goal.

A changed requirement or check needs the person's decision, whether it makes the gate weaker or stronger. A round count ends no owed work.
