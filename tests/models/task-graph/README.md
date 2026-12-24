# Task graph model

This model states INFRA-3570's engine design for one issue: the architect's plan is a graph of tasks, Dispatch holds the plan and the agents' reports, and the daemon holds task status and its agents.
The daemon reads the current plan and reports from Dispatch, not history, and starts the agents that should exist.

## Files

| File | What it holds |
| --- | --- |
| `task_graph.qnt` | The model. `RULES` is the set of rules in force; `MAX_FAULTS` bounds the faults of one behaviour. |
| `task_graph_checks.qnt` | `task_graph_all` (every rule) and `task_graph_no_r1` .. `task_graph_no_r7` (one rule left out each), with three faults. |
| `task_graph_test.qnt` | Scripted runs: for R1, R3, R4 and R6, the run that breaks the property with the rule left out, and the same run with every rule in force, stopped by the rule or ending with the property holding. |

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
| R3 | The first failure of a T or R round that names a task reopens it at once (one new round). A later failure of the same round that names the same task goes to that task's reopened round (`briefs`) and does not reopen it again. J, T and R run again once the reopened task is done, because their saved starts no longer match the upstream rounds. | Every failure reopens what it names. |
| R4 | A pass that Dispatch voids does not count; the daemon starts that check again in a new round, and M waits. | The daemon ignores voids. |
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
| A pass stops counting while M waits (M not started). | `voidPass` |
| A plan edit removes the waiting task R. | `editPlan` |

## Properties

| Property | Definition |
| --- | --- |
| P1 `p1` | No (task, round) has two live processes. |
| P2 `p2` | At the merge, every task M needs, directly or not, passed its current round (not voided), and that round began on the current rounds upstream. The model computes this at the merge from ghost state (`sent`, `began`), not from the daemon's view. |
| P3 `p3` | From the state, the fixed fault-free schedule `MOVE_LIST` (the first enabled daemon or agent step, every agent passing) reaches the merge within 60 steps. This is an invariant over a pure bounded function: it shows that one fault-free run finishes, not that every one does, and a run longer than 60 steps would show as a failure. |
| P4 `p4` | (a) A report Dispatch accepted for a task's current round is readable in Dispatch or in task status. (b) A counted failure that names a task reaches the round its reopen made, whether that failure reopened the task or came second. |

## Results

`task_graph_all` holds P1-P4 under `quint run`; each mutant breaks the property named for it.
The commands and their output are in the branch's commit message.
