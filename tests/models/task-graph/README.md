# Task graph model

This model states INFRA-3570's engine design for one issue: the architect's plan is a graph of tasks, Dispatch holds the plan and the agents' reports, and the daemon holds task status and its agents.
The daemon reads the current plan and reports from Dispatch, not history, and starts the agents that should exist.

## Files

| File | What it holds |
| --- | --- |
| `task_graph.qnt` | The model. `RULES` is the set of rules in force; `MAX_FAULTS` bounds the faults of one behaviour. |
| `task_graph_checks.qnt` | `task_graph_all` (every rule) and `task_graph_no_r1` .. `task_graph_no_r7` and `task_graph_no_mc` (one rule left out each), with three faults. |
| `task_graph_test.qnt` | Scripted runs: for R1, R3, R4, R6, R7 and MC, the run with the rule left out, and the same runs with every rule in force. |

## The plan

A and B implement, in parallel, and need nothing.
J joins their work and needs A and B.
T tests and R reviews; each needs J.
M merges and needs T and R.
The fault "a plan edit removes a waiting task" moves the plan to version 2, without R, in which M needs T alone, or to an invalid version 2 in which M still needs R.

## Rules

Each rule is a name in `RULES`; a mutant leaves one out.

| Rule | Reading in the model | Without it |
| --- | --- | --- |
| R1 | A report names its task and round; the daemon counts only reports for the task's current round. | A report carries no round; Dispatch keeps the latest per task, and the daemon reads it as current. |
| R2 | The daemon saves a start under the key (task, round) before the process starts. A saved start with no live process and no report is started again, also after a boot. An agent is alive if and only if its process is. | The process starts first and its start is saved in a later step; the daemon knows a process only through a saved start and starts no saved start again. |
| R3 | The first failure of a T or R round that names a task reopens it at once (one new round). A later failure of the same round that names the same task goes to that task's reopened round (`briefs`) and does not reopen it again. J, T and R run again once the reopened task is done, because their saved starts no longer match the upstream rounds. If the reopened round has already ended when the later failure arrives, the failure is kept in `briefs` and nothing else happens: INFRA-3570's owner ruled (2026-12-24 18:14Z) that it needs no action, because J, T and R run again on the fixed work and R's next review covers it. | Every failure reopens what it names. |
| R4 | A pass that Dispatch voids does not count; the daemon starts that check again in a new round, and M waits. | The daemon ignores voids. P2 still holds, because MC refuses the merge, but the issue cannot finish: M's start is not stale, and the voided check never runs again. |
| MC | Dispatch's before-merge check, as the owner ruled for a pass that stops counting after M has started (2026-12-24 18:14Z): at the moment of merging, every pass M's round started on still counts, or the merge is refused. A refused merge ends M's round without a merge; M stays open and runs again once the voided check has passed again. | Dispatch merges whatever M's agent asks. |
| R5 | A plan edit is a new version that states its own needs. A version with a need that names no task of the plan is rejected. A removed task's agent ends, and its report counts for nothing. | The invalid version is accepted. |
| R6 | M starts only when every task it needs passed its current round, and that round began on the current rounds of every task upstream (A, B and J). | M starts when T's and R's latest rounds passed. |
| R7 | A task already started when its input reopens keeps running; when it reports, its saved start no longer matches the upstream rounds, so it runs again in a new round before anything merges. | The daemon tells it of the new round by moving its saved start onto the new rounds. No property fails: J runs again after the reopen, so the told task's start is stale again and R6 stops the merge. R7's second clause follows from R6 for a check downstream of J. |
| R8 | Work that has merged is never reopened: no action reopens M or changes rounds after the merge. The model has no post-merge defect and no flag for R8. | Not modelled. |

## Faults

Each fault is a nondeterministic action and counts against `MAX_FAULTS`.

| Fault | Action |
| --- | --- |
| The daemon crashes, including between saving a start and the process starting. | `crashDaemon`; `boot` brings it back. Agents keep running and keep reporting to Dispatch while it is down. |
| An agent's process dies. | `crashAgent` |
| A report arrives twice, or late from a replaced agent. | `redeliver` stores again the oldest report the task's agents sent. |
| T or R fails, naming A, B or both; both may fail the same task in one round. | `failCheck` |
| A pass stops counting before the merge, while M waits or after M has started. | `voidPass` |
| A plan edit removes the waiting task R. | `editPlan` |

## Properties

| Property | Definition |
| --- | --- |
| P1 `p1` | No (task, round) has two live processes. |
| P2 `p2` | At the merge, every task M needs, directly or not, passed its current round (not voided), and that round began on the current rounds upstream (R6, with J named, as the owner ruled at 18:14Z). The model computes this at the merge from ghost state (`sent`, `began`), not from the daemon's view. |
| P3 `p3` | From the state, the fixed fault-free schedule `MOVE_LIST` (the first enabled daemon or agent step, every agent passing) reaches the merge within 60 steps. This is an invariant over a pure bounded function: it shows that one fault-free run finishes, not that every one does, and a run longer than 60 steps would show as a failure. |
| P4 `p4` | (a) A report Dispatch accepted for a task's current round is readable in Dispatch or in task status. (b) A counted failure that names a task reaches the round its reopen made, whether that failure reopened the task or came second. |

## Results

Run from this directory with Quint 0.35.0 (Rust evaluator). Holds are `quint run` simulations, not exhaustive checks.

| Check | Command | Result |
| --- | --- | --- |
| P1, P2, P4 hold, every rule | `quint run task_graph_checks.qnt --main=task_graph_all --invariant=pN --max-samples=10000 --max-steps=50 --seed=0x3570` | `[ok] No violation found` for each |
| P3 holds, every rule | `quint run task_graph_checks.qnt --main=task_graph_all --invariant=p3 --max-samples=500 --max-steps=50 --seed=0x3570` | `[ok] No violation found` (each state evaluates a 60-step run, so fewer samples) |
| The model merges | the P1 command with `--invariant=mergedWitness` | `[violation]`: a merge is reached |
| P1 fails without R2 | `quint run task_graph_checks.qnt --main=task_graph_no_r2 --invariant=p1 --max-samples=5000 --max-steps=4 --seed=0x3570` | B started unsaved, daemon crash, boot, B started again: two live agents for (B, 0) |
| P3 fails without R2 | `quint run task_graph_checks.qnt --main=task_graph_no_r2 --invariant=p3 --max-samples=3000 --max-steps=2 --seed=0x3570` | A started unsaved, A's process dies; nothing starts it again |
| P3 fails without R5 | `quint run task_graph_checks.qnt --main=task_graph_no_r5 --invariant=p3 --max-samples=3000 --max-steps=1 --seed=0x3570` | the invalid plan is accepted; M needs R, which is no task |
| P3 fails without R4 | `quint test task_graph_test.qnt --main=task_graph_test_no_r4` | T's pass is voided while M waits; M starts on it, MC refuses the merge, and nothing runs T again |
| P2 fails without MC | `quint test task_graph_test.qnt --main=task_graph_test_no_mc` | M starts on T's and R's passes, T's pass is voided, M merges |
| P2 fails without R6 | `quint test task_graph_test.qnt --main=task_graph_test_no_r6` | T passes on J's round 0, R fails A; A, J and R run again; M merges on T's stale pass |
| P4 fails without R1 | `quint test task_graph_test.qnt --main=task_graph_test_no_r1` | T's round-1 pass is replaced in Dispatch by a late copy of its round-0 pass before the daemon reads it |
| P4 fails without R3 | `quint test task_graph_test.qnt --main=task_graph_test_no_r3` | T fails A, A reopens; R fails A, A reopens again; R's failure never reaches round 1 |
| Every rule stops those runs | `quint test task_graph_test.qnt --main=task_graph_test_all` | 5 passing; after the void with M started, the merge is refused and P3 holds |
| Without R7 no property fails | `quint test task_graph_test.qnt --main=task_graph_test_no_r7` | 1 passing: T's told pass is stale after J runs again, so M cannot start |

Random simulation did not break P2 without R6, nor P4 without R1 or R3, in 20,000 samples of 60 steps, nor in 10,000 samples of 50 steps after faults were weighted to one step in eight; nor P2 without MC in 10,000 samples of 50 steps. Each of those breaks needs a fault late in a run and then one particular interleaving, so the scripted runs show them. The holds above are therefore weaker evidence for P2 and P4 than for P1 and P3.

`quint verify` (Apalache) runs on this model, but on `task_graph_no_r3` it reached depth 5 of 15 in ten minutes, so no exhaustive result is reported.
The model is not listed in `tests/models/manifest.json`: its mutants are rule flags, not the fault patches the model runner applies.
