# Task graph model

This model states INFRA-3570's engine design: an architect's plan is a graph of tasks, Dispatch holds the plans and the agents' reports, and the daemon holds task status and its agents.
The daemon reads the current plans and reports from Dispatch, not history, and starts the agents that should exist.
The design page is INFRA-3570's "How Legion carries out an architect's plan"; each rule below quotes the page text it rests on, with the INFRA-3570 owner's rulings of 2026-12-24.

## Files

| File | What it holds |
| --- | --- |
| `task_graph.qnt` | The model. `RULES` is the set of rules in force; `MAX_FAULTS` bounds the faults of one behaviour. |
| `task_graph_checks.qnt` | `task_graph_all` (every rule) and `task_graph_no_<rule>` (one rule left out each), with three faults. |
| `task_graph_test.qnt` | Scripted runs: for each rule whose break needs one particular interleaving, the run with the rule left out, and the same runs with every rule in force. |

## The plans

Issue I: A and B implement, in parallel. J joins their work and needs A and B. T, U and R check J's work; each needs J. T attests A, U attests B, and R attests both. M merges and needs T, U and R.
Issue X: Y, and its merge MX, which needs Y.
A waits for task Y, or for the whole issue X (done when MX merges); `init` chooses one.

## Rules

Each rule is a name in `RULES`; a mutant leaves one out.

| Rule | Page text | Reading in the model | Without it |
| --- | --- | --- | --- |
| R1 | "A report says which attempt of the task it is for. A report for an old attempt changes nothing." | The daemon counts only reports for the task's current round. | A report carries no round; Dispatch keeps the latest per task, and the daemon reads it as current. |
| R2 | "It records a start before it launches the agent. After a crash it checks whether that agent exists, and launches it only if it does not." "The process shows whether an agent is alive. No timer judges an agent by its silence." | The daemon saves a start under (task, round) before the process starts. A saved start with no live process and no report is started again, also after a boot. The daemon knows a finished agent by its process's exit (owner, 18:14Z). | The process starts first and its start is saved later; the daemon knows a process only through a saved start and starts no saved start again. |
| R3 | Page: "When a check fails, the daemon waits for the other checks already running on the same work, and sends all their findings back together." Brief rule 4 (`tasks-replace-steps-brief-md`, version 4): "At the first failure the daemon fixes the set of checks to wait for: those running at that moment that attest at least one of the same task attempts as the failed check. It starts no new check on those attempts. A check in the set whose agent exits without a report is started again. When all have reported, the daemon reopens each named task once and gives its agent every report." | At a check's first failure (`open`), the daemon fixes the set: the failed check and the running checks that attest one of the same task attempts. While the set waits, no new check starts on those attempts. When every check of the set has reported (`close`), each named task reopens once, and its new round gets every report of the set. A check in the set that exits without a report is started again by R2. | The first failure reopens what it names at once; a later failure of the same round naming the same task goes to that task's reopened round. |
| MERGE | Brief rule 4: "When two such sets share a check, they become one: their reports and named tasks are combined, each named task attempt is reopened once." | A set that shares a check with a waiting set joins it. | The sets stay apart, and each reopens what its reports name. |
| R4 | "Dispatch holds ... whether a test or review still counts." | A pass Dispatch voids does not count; the daemon starts that check again in a new round. | The daemon ignores voids. |
| MC | "Nothing merges unless its tests and reviews still count at that moment. Dispatch's check on the pull request makes sure of it." | At the moment of merging, every pass M's round started on still counts, or the merge is refused; M stays open and runs again once the voided check has passed again (owner, 18:14Z). | Dispatch merges whatever M's agent asks. |
| R5 | (owner, 18:49Z: inside one plan, a version with a need naming no task of that plan is rejected, as main checks today) | An edit of I's plan removes R. The valid version states M's new needs (M needs T and U); the version in which M still needs R is rejected. A removed task's agent ends, and its report counts for nothing. | The invalid version is accepted. |
| R6 | Page: "When A is done, J, T and R run again, because the work they used has changed." Brief rule 6: "When a reopened task is ready again, every direct and indirect task that used its work runs again, and passes that rested on the old work no longer count." | M starts only when every task it waits on passed its current round, and that round began on the current rounds of every task upstream (A, B, J, and Y when A waits for it) (owner, 18:14Z, J named). | M starts when the latest rounds of T, U and R passed. |
| R7 | Brief rule 6: "A dependent that is already running keeps running and is told." | A task already started when its input reopens keeps running, and runs again later because its start no longer matches the upstream rounds. For example, U keeps running when T's and R's failures reopen A. | The daemon moves that task's saved start onto the new rounds. |
| TOLD | "If a task that others wait for is removed from its plan, they keep waiting, and their architects are told." (owner, 18:49Z: across issues only) | An edit of X's plan drops Y (MX now needs nothing). A keeps waiting, Y's agent ends, and I's architect gets a notice. An architect with a notice writes a new version without that wait, which lets the run finish. | No one is told, so no architect acts. |
| LOOP | "A task can wait for another task or for a whole issue, in its own plan, in another issue or in another project. The rule is the same everywhere. Dispatch refuses waits that form a loop." | An edit of X's plan makes Y wait for the whole issue I, whose A waits for Y or X. Dispatch refuses it, and the plans stay as they were. | Dispatch accepts the loop. |
| R8 | "Merged work is never reopened: a defect found later becomes a new task." | No action reopens M or changes rounds after the merge. The model has no post-merge defect and no flag for R8. | Not modelled. |

## Faults

Each fault is a nondeterministic action and counts against `MAX_FAULTS`.

| Fault | Action |
| --- | --- |
| The daemon crashes, including between saving a start and the process starting. | `crashDaemon`; `boot` brings it back. Agents keep running and keep reporting to Dispatch while it is down. |
| An agent's process dies, for example R exits without reporting while T has failed. | `crashAgent` |
| A report arrives twice, or late from a replaced agent. | `redeliver` stores again the oldest report the task's agents sent. |
| T, U or R fails, naming one or more of the tasks it attests: T names A, U names B, R names A, B or both. | `failCheck` |
| A pass stops counting before the merge, while M waits or after M has started. | `voidPass` |
| An edit of I's plan removes R. | `editPlan` |
| An edit of X's plan drops Y, which A waits for. | `dropCross` |
| An edit of X's plan adds a wait that forms a loop across the two issues. | `addLoop` |

## Properties

| Property | Definition |
| --- | --- |
| P1 `p1` | No (task, round) has two live processes. |
| P2 `p2` | At the merge, every task M waits on, directly or not, passed its current round (not voided), and that round began on the current rounds upstream. The model computes this at the merge from ghost state (`sent`, `began`), not from the daemon's view. |
| P3 `p3` | From the state, the fixed fault-free schedule `MOVE_LIST` (the first enabled architect, daemon or agent step, every agent passing, architects acting on their notices) reaches I's merge within 70 steps. This is an invariant over a pure bounded function: it shows that one fault-free run finishes, not that every one does, and a run longer than 70 steps would show as a failure. |
| P4 `p4` | (a) A report Dispatch accepted for a task's current round is readable in Dispatch or in task status. (b) A counted failure that names a task reaches the round its reopen made. |
| P5 `p5` | Every task that waits on a task another issue's plan dropped has its architect told. |
| P6 `p6` | A reopened round of A or B, once started, holds every counted failure that names it and checked the same J round, and a task reopens at most once for the check reports of one J round. This covers the merged case: T and U fail while R runs, then R fails A and B; A and B each reopen once, with all three reports. |

## Results

Run from this directory with Quint 0.35.0 (Rust evaluator) and `--seed=0x3570`. Holds are `quint run` simulations, not exhaustive checks.

| Check | Command | Result |
| --- | --- | --- |
| P1, P2, P4, P5, P6 hold, every rule | `quint run task_graph_checks.qnt --main=task_graph_all --invariant=pN --max-samples=10000 --max-steps=60` | `[ok] No violation found` for each |
| P3 holds, every rule | `quint run task_graph_checks.qnt --main=task_graph_all --invariant=p3 --max-samples=300 --max-steps=60` | `[ok] No violation found` (each state evaluates a 70-step run, so fewer samples) |
| The model merges | the P1 command with `--invariant=mergedWitness` | `[violation]`: a merge is reached |
| P1 fails without R2 | `quint run task_graph_checks.qnt --main=task_graph_no_r2 --invariant=p1 --max-samples=5000 --max-steps=4` | Y started unsaved, daemon crash, boot, Y started again: two live agents for (Y, 0) |
| P3 fails without R2 | `quint run task_graph_checks.qnt --main=task_graph_no_r2 --invariant=p3 --max-samples=3000 --max-steps=2` | Y started unsaved, Y's process dies; nothing starts it again |
| P3 fails without R5 | `quint run task_graph_checks.qnt --main=task_graph_no_r5 --invariant=p3 --max-samples=3000 --max-steps=1` | the version in which M still needs the removed R is accepted |
| P5 and P3 fail without TOLD | `quint run task_graph_checks.qnt --main=task_graph_no_told --invariant=p5 --max-samples=3000 --max-steps=1` (and `--invariant=p3`); `quint test task_graph_test.qnt --main=task_graph_test_no_told` | X's plan drops Y; A still waits for Y and no architect is told |
| P3 fails without LOOP | `quint run task_graph_checks.qnt --main=task_graph_no_loop --invariant=p3 --max-samples=3000 --max-steps=1` | Y waits for the whole issue I while A waits for X: a deadlock |
| P6 fails without R3 | `quint test task_graph_test.qnt --main=task_graph_test_no_r3` | T fails A, A reopens at once and its new round starts; R then fails A, and that round never had R's report |
| P6 fails without MERGE | `quint test task_graph_test.qnt --main=task_graph_test_no_merge` | T fails A and U fails B while R runs; R fails A and B; the sets {T, R} and {U, R} close apart, and A and B each reopen twice |
| P3 fails without R4 | `quint test task_graph_test.qnt --main=task_graph_test_no_r4` | T's pass is voided while M waits; M starts on it, MC refuses the merge, and nothing runs T again |
| P2 fails without MC | `quint test task_graph_test.qnt --main=task_graph_test_no_mc` | M starts on the passes of T, U and R; T's pass is voided; M merges |
| P2 fails without R6 | `quint test task_graph_test.qnt --main=task_graph_test_no_r6` | R fails A; A and J run again and R passes; M merges on T's and U's stale passes |
| P4 fails without R1 | `quint test task_graph_test.qnt --main=task_graph_test_no_r1` | T's round-1 pass is replaced in Dispatch by a late copy of its round-0 pass before the daemon reads it |
| Every rule stops those runs, and the owner's cases hold | `quint test task_graph_test.qnt --main=task_graph_test_all` | 9 passing, among them: R exits without a report while T has failed, R2 starts it again and A reopens (P3, P6); T names A and R names B, both reopen once with both reports; T and U fail while R runs, then R fails A and B, and A and B each reopen once with all three reports |

Random simulation (10,000 samples of 60 steps) did not break P2 without R6 or MC, P4 without R1, or P6 without R3 or MERGE; each of those breaks needs faults late in a run and then one particular interleaving, so the scripted runs show them. The holds are therefore weaker evidence for P2, P4 and P6 than for the other properties.

`quint verify` (Apalache) runs on this model but is slow: on an earlier version, `task_graph_no_r3` reached depth 5 of 15 in ten minutes.
The model is not listed in `tests/models/manifest.json`: its mutants are rule flags, not the fault patches the model runner applies.

## What the page leaves open

1. The page says the daemon waits for "the other checks already running on the same work"; brief rule 4 says the checks running "that attest at least one of the same task attempts". They differ when two checks check the same work but attest different tasks: T (attests A) and U (attests B) both check J, so by the page T waits for U, and by the brief it does not. The model follows the brief.
2. Neither text says whether a check whose start is saved but whose process has died is "running" at the first failure. The model counts it as running, so it joins the set, and R2 starts it again.
3. The removal sentence ("If a task that others wait for is removed from its plan, they keep waiting, and their architects are told") reads as covering waits inside one plan too. The owner ruled it applies only across issues, and R5 rejects the in-plan case. The page does not say so.
4. A CI failure "goes to the implementing agent at once" (brief rule 5), and merged sets share "a CI fix that is already running". CI is not modelled.
5. Brief rule 2: a failure from a check that attests several tasks and names none is an incomplete report. The model has no unnamed failure.
6. R8: nothing on the page or in the fault list produces a defect after the merge, so R8 is not modelled.
7. P4's "eventually" is checked as an invariant (readable or applied), not as a temporal property.
