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

Issue I: A and B implement, in parallel. J joins their work and needs A and B. T tests and R reviews; each needs J. M merges and needs T and R.
Issue X: Y, and its merge MX, which needs Y.
A waits for task Y, or for the whole issue X (done when MX merges); `init` chooses one.

## Rules

Each rule is a name in `RULES`; a mutant leaves one out.

| Rule | Page text | Reading in the model | Without it |
| --- | --- | --- | --- |
| R1 | "A report says which attempt of the task it is for. A report for an old attempt changes nothing." | The daemon counts only reports for the task's current round. | A report carries no round; Dispatch keeps the latest per task, and the daemon reads it as current. |
| R2 | "It records a start before it launches the agent. After a crash it checks whether that agent exists, and launches it only if it does not." "The process shows whether an agent is alive. No timer judges an agent by its silence." | The daemon saves a start under (task, round) before the process starts. A saved start with no live process and no report is started again, also after a boot. The daemon knows a finished agent by its process's exit (owner, 18:14Z). | The process starts first and its start is saved later; the daemon knows a process only through a saved start and starts no saved start again. |
| R3 | "When a check fails, the daemon waits for the other checks already running on the same work, and sends all their findings back together." "The daemon reopens A once, even if R names it too." | When T or R fails, the daemon waits until every check of the plan has reported on its current round, then reopens each task the failures name once, and gives each reopened round all those reports (owner, 18:51Z). If R exits without reporting, R2 starts it again. | The first failure reopens what it names at once; a later failure of the same round naming the same task goes to that task's reopened round. |
| R4 | "Dispatch holds ... whether a test or review still counts." | A pass Dispatch voids does not count; the daemon starts that check again in a new round. | The daemon ignores voids. |
| MC | "Nothing merges unless its tests and reviews still count at that moment. Dispatch's check on the pull request makes sure of it." | At the moment of merging, every pass M's round started on still counts, or the merge is refused; M stays open and runs again once the voided check has passed again (owner, 18:14Z). | Dispatch merges whatever M's agent asks. |
| R5 | (owner, 18:49Z: inside one plan, a version with a need naming no task of that plan is rejected, as main checks today) | An edit of I's plan removes R. The valid version states M's new needs (M needs T alone); the version in which M still needs R is rejected. A removed task's agent ends, and its report counts for nothing. | The invalid version is accepted. |
| R6 | "When A is done, J, T and R run again, because the work they used has changed." | M starts only when every task it waits on passed its current round, and that round began on the current rounds of every task upstream (A, B, J, and Y when A waits for it) (owner, 18:14Z, J named). | M starts when T's and R's latest rounds passed. |
| R7 | (none on the page) | A task already started when its input reopens keeps running, and runs again later because its start no longer matches the upstream rounds. | The daemon moves that task's saved start onto the new rounds. Under R3 no check is running when a task reopens, so in this plan no property depends on R7. |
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
| T or R fails, naming A, B or both. | `failCheck` |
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
| P6 `p6` | A reopened round of A or B, once started, holds a report from every check of the plan (T's and R's), and a task reopens at most once for the check reports of one J round. |

## Results

Run from this directory with Quint 0.35.0 (Rust evaluator) and `--seed=0x3570`. Holds are `quint run` simulations, not exhaustive checks.

RESULTS_TABLE

Random simulation did not break P2 without R6 or MC, nor P4 without R1, at the bounds above; each of those breaks needs a fault late in a run and then one particular interleaving, so the scripted runs show them. The holds are therefore weaker evidence for P2 and P4 than for the other properties.

`quint verify` (Apalache) runs on this model but is slow: on an earlier version, `task_graph_no_r3` reached depth 5 of 15 in ten minutes.
The model is not listed in `tests/models/manifest.json`: its mutants are rule flags, not the fault patches the model runner applies.

## What the page leaves open

1. R3 says the daemon waits for "the other checks already running on the same work". It does not say whether it waits for a check that is not running when the first one fails: R exited, R crashed before it started, or R is not started yet. The model waits for every check of the plan, and R2 starts R again.
2. The removal sentence ("If a task that others wait for is removed from its plan, they keep waiting, and their architects are told") reads as covering waits inside one plan too. The owner ruled it applies only across issues, and R5 rejects the in-plan case. The page does not say so.
3. The page does not say what a voided pass after M has started does to M. The model follows the owner's ruling: Dispatch refuses the merge, and M stays open until the check passes again.
4. Under R3 no check is running when a task reopens, so R7 ("a dependent already running when its input reopens keeps running and is told") has no case in this plan. It would have one in a plan where a task that is not a check depends on a reopened task and runs alongside the checks.
5. A CI failure "goes to the implementing agent at once". CI is not modelled.
6. R8: nothing on the page or in the fault list produces a defect after the merge, so R8 is not modelled.
7. P4's "eventually" is checked as an invariant (readable or applied), not as a temporal property.
