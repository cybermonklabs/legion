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
| `task_take.qnt`, `task_take_checks.qnt`, `task_take_test.qnt` | The task-take model, separate from the graph: see "Task-take model" at the end. |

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
| CIOPEN | Brief rule 5: "A CI failure goes to the implementing agent at once. The checks that are running go on. Their findings go to the agent that is fixing, and the task stays open until they have all reported, so no finding is lost and the task is not reopened a second time." | A CI failure on A's finished attempt a (`ciFail`) reopens A at once: this round is the CI fix, and its brief starts with the CI finding. The checks running on attempt a form the CI fix's waiting set, merged with any set it shares a check with. A's fixing agent cannot finish while a waiting set still checks attempt a. | The fixing agent can finish before the running checks report, so their findings arrive after the fix. |
| CIFOLD | Brief rule 5, as above. | When a waiting set closes and names A while A's CI fix of the same attempt runs, A is not reopened; the fix's round gets the set's reports. | A is reopened a second time. |
| CISHARE | Brief rule 4: "When two such sets share a check, they become one: ... each named task attempt is reopened once, and a CI fix that is already running is shared." | When the CI fix's set merged with another waiting set, the merged set's close also folds into the running CI fix. | The merged set starts a second fix: A is reopened again. |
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
| A's CI fails on A's finished attempt (CI runs on A's work, the implementing task). | `ciFail` |

## Properties

| Property | Definition |
| --- | --- |
| P1 `p1` | No (task, round) has two live processes. |
| P2 `p2` | At the merge, every task M waits on, directly or not, passed its current round (not voided), and that round began on the current rounds upstream. The model computes this at the merge from ghost state (`sent`, `began`), not from the daemon's view. |
| P3 `p3` | From the state, the fixed fault-free schedule `MOVE_LIST` (the first enabled architect, daemon or agent step, every agent passing, architects acting on their notices) reaches I's merge within 70 steps. This is an invariant over a pure bounded function: it shows that one fault-free run finishes, not that every one does, and a run longer than 70 steps would show as a failure. |
| P4 `p4` | (a) A report Dispatch accepted for a task's current round is readable in Dispatch or in task status. (b) A counted failure that names a task reaches the round its reopen made. |
| P5 `p5` | Every task that waits on a task another issue's plan dropped has its architect told. |
| P6 `p6` | A reopened round of A or B, once started, holds every counted failure that names it and checked the same J round, and a task reopens at most once for the check reports of one J round. This covers the merged case: T and U fail while R runs, then R fails A and B; A and B each reopen once, with all three reports. |
| P7 `p7` | A CI fix of A's attempt a does not finish while a check that was running on attempt a at the CI failure has not reported (no finding is lost, the task stays open until they all report); and every report a reopened round (x, n) holds checked x's attempt n - 1 (no attempt is reopened twice). |

## Results

Run from this directory with Quint 0.35.0 (Rust evaluator) and `--seed=0x3570`. Holds are `quint run` simulations, not exhaustive checks.

| Check | Command | Result |
| --- | --- | --- |
| P1, P2, P4, P5, P6, P7 hold, every rule | `quint run task_graph_checks.qnt --main=task_graph_all --invariant=pN --max-samples=10000 --max-steps=60` | `[ok] No violation found` for each |
| P3 holds, every rule | `quint run task_graph_checks.qnt --main=task_graph_all --invariant=p3 --max-samples=300 --max-steps=60` | `[ok] No violation found` (each state evaluates a 70-step run, so fewer samples) |
| The model merges | the P1 command with `--invariant=mergedWitness` | `[violation]`: a merge is reached |
| P1 fails without R2 | `quint run task_graph_checks.qnt --main=task_graph_no_r2 --invariant=p1 --max-samples=5000 --max-steps=4` | a task started unsaved, daemon crash, boot, the task started again: two live agents for one (task, round) |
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
| P7 fails without CIOPEN | `quint test task_graph_test.qnt --main=task_graph_test_no_ciopen` | CI fails A's attempt 0 while T and R run; A's CI fix starts and finishes before T and R report |
| P7 fails without CIFOLD | `quint test task_graph_test.qnt --main=task_graph_test_no_cifold`; also `quint run task_graph_checks.qnt --main=task_graph_no_cifold --invariant=p7 --max-samples=10000 --max-steps=60` (`[violation]`) | CI fails A's attempt 0; T fails A and R passes during the fix; the CI fix's set closes and reopens A a second time (round 2) |
| P7 fails without CISHARE | `quint test task_graph_test.qnt --main=task_graph_test_no_cishare` | T fails A (set {T, R}); CI fails A (set {C, R}, merged into {T, R, C}); R fails A and B; the merged set reopens A a second time instead of sharing the running fix |
| Every rule stops those runs, and the owner's cases hold | `quint test task_graph_test.qnt --main=task_graph_test_all` | 12 passing, among them: R exits without a report while T has failed, R2 starts it again and A reopens (P3, P6); T names A and R names B, both reopen once with both reports; T and U fail while R runs, then R fails A and B, and A and B each reopen once with all three reports; the three CI runs above keep A at round 1 with every finding in its fix |

Random simulation (10,000 samples of 60 steps) did not break P2 without R6 or MC, P4 without R1, P6 without R3 or MERGE, or P7 without CIOPEN or CISHARE; each of those breaks needs faults late in a run and then one particular interleaving, so the scripted runs show them. The holds are therefore weaker evidence for P2, P4, P6 and P7 than for the other properties.

`quint verify` (Apalache) runs on this model but is slow: on an earlier version, `task_graph_no_r3` reached depth 5 of 15 in ten minutes.
The model is not listed in `tests/models/manifest.json`: its mutants are rule flags, not the fault patches the model runner applies.

## The owner's answers (2026-12-24, 19:15Z)

1. Brief rule 4 is right: a failed check waits only for the running checks that attest at least one of the same task attempts, so T (attests A) does not wait for U (attests B). The page's wider wording ("the other checks already running on the same work") is to be corrected.
2. A check whose start is saved counts as running until it has reported, and R2 starts it again if its process died. The model does this.
3. The removal rule ("they keep waiting, and their architects are told") is for waits across issues only; inside one plan R5 rejects the version.

## Choices and what the texts leave open

1. CI runs on A, the implementing task, not on J's work. Rule 5 sends a CI failure to "the implementing agent" and keeps "the task" open, both singular. J's work has two implementers, and J's own agent prepares the join (brief rule 9), so a CI failure on J's pull request would not name one implementing agent. The texts do not say which agent fixes a CI failure on a join.
2. Rule 5's "the checks that are running" does not say running on what. The model reads it as rule 4 does: the checks running that attest the attempt CI failed on (T and R for A; U, which attests B, goes on unwaited).
3. Neither rule covers a check set that has all its reports but has not closed when CI fails on the same attempt (T failed A and R passed, then CI fails A). The model folds that set into the CI fix too, and the fix cannot finish until it closes.
4. The model has one CI failure per attempt, on a finished attempt. The texts do not say what happens when CI fails again on the fix while checks of the old attempt are still running.
5. Brief rule 2: a failure from a check that attests several tasks and names none is an incomplete report. The model has no unnamed failure.
6. R8: nothing on the page or in the fault list produces a defect after the merge, so R8 is not modelled.
7. P4's "eventually" is checked as an invariant (readable or applied), not as a temporal property.

# Task-take model

`task_take.qnt` states the take rule of `engine-design-md` version 5 and rules 4 and 8 of `tasks-replace-steps-brief-md` version 6, with the INFRA-3570 owner's answers of 19:25Z and 19:31Z. It needs none of the graph rules.
One task X in issue I, two daemons D1 and D2 (one team each), and two checks K1 and K2 of X's work. Dispatch holds X's holder, attempt, result and plan version, the input W's attempt, the grants by request id, the checks and the waiting set of a failed round. Messages to and from Dispatch wait in queues while it is down.

## Rules

| Rule | Text | Reading in the model | Without it |
| --- | --- | --- | --- |
| R-take | Page: "it takes the task in Dispatch, which gives each task to one team only." | Dispatch grants a take only if nobody holds X (compare and set). | A second take is granted while X is held. |
| R-attempt | Brief rule 8: "A take by a team starts a new attempt; a reopening under rule 4 or 5 also starts one, and the team keeps the task." | Each new grant, and each reopening, starts a new attempt; the holder keeps X on a reopening. | A take keeps the attempt number. |
| R-old | Page: "A report says which attempt of the task it is for. A report for an old attempt changes nothing." | A report counts only if its attempt is X's attempt. | Every report counts. |
| R-idem | Brief rule 8: "A repeated take returns the grant it made"; owner (3): the daemon acts on Dispatch's record of who holds X. | A repeated take by the holder returns its grant; a daemon whose answer was lost adopts the attempt Dispatch records for it. | The daemon acts only on answers. |
| R-record | Page: "It records the start, then launches the agent." | The start is recorded when the yes arrives, before the launch. | The daemon launches first and records later. |
| R-exist | Page: "After a crash it checks whether that agent exists, and launches it only if it does not." Owner (4): a launch is keyed by (task, attempt). | `R-exist-check`: no launch while an agent of that attempt is live. `R-exist-key`: a second launch of a key starts no second agent. | Both off, or each alone. |
| R-seen | Owner (4): "If the agent ends without a report, the same daemon launches again under the same attempt, but only after it has seen that the earlier launch ended." | The daemon launches again only after `seeEnd`. | It launches again without having seen the end. |
| R-stop | Page: "When a team stops, its tasks are open again once its agents have ended." | A stopped team releases X only when it has no live or launching agent, also after its own crash. | It releases X at once. |
| R-plan | Brief rule 8: the take names "the plan version, and the attempts of the inputs that the daemon read"; Dispatch "refuses the take if the plan version or an input's attempt has changed". | Dispatch compares the take's plan version and W's attempt with its own. | Dispatch grants without comparing (`task_take_no_plan` drops R-ready too). |
| R-ready | Proposed (see "Open cases"). | Dispatch also checks at the take that X is in the plan and ready. | Not on the page. |
| R-down | Owner: no launch without Dispatch's yes. | A daemon launches only on a recorded grant. | A daemon launches on its own reading that X is open. |
| DSET | Brief rule 4: "In the same transaction that accepts the first failure, it fixes the set of checks to wait for ... From then on it refuses a take of a new check on those attempts, also when the daemon is down and has not seen the failure." | Dispatch fixes the set when it accepts a check's failure, refuses a take of a new check on that attempt, and opens one new attempt of X (the team keeps X) when the set has reported. | X's daemon fixes the set when it learns of the failure. |
| RID | Brief rule 8: "A repeated take returns the grant it made, or says that the attempt is over; it never brings back a released task." | The take carries a request id the daemon saves first; Dispatch stores the grant under it; a repeated take of a released grant is refused. | The repeated take brings back the old grant and holder. |
| CONFIRM | Brief rule 8: "The daemon saves the start, confirms that its team still has the task, then launches." | Before a launch the daemon confirms in Dispatch that it holds X under its recorded attempt; with Dispatch down it does not launch. | The daemon launches on its recorded start, also while Dispatch is down. |
| RESTART | Owner (6i): a crashed daemon comes back. | `restart` is a move. | A daemon may never come back. |
| PERSON | Owner (6ii): "If the daemon does not come back, a person may release its tasks, after the old agents have ended." | `personRelease` (X) and `personReleaseCheck` (a check) when the holder's daemon is down; `PERSON-check`: only once its agents have ended. | No one releases; or (PERSON-check off) the person releases while an agent runs. |

## Faults

| Case | Action |
| --- | --- |
| (a) both daemons take X in the same step | `takeBoth` |
| (b1, b2) a daemon crashes after Dispatch's yes and before the launch, or after the launch and before it learns the launch worked | `crash` |
| (c) Dispatch's answer to a take is lost | `loseAnswer` |
| (d) the holding team stops while its agent runs; the other team wants X; the old agent reports later | `stopTeam`, with reports waiting in Dispatch's queue |
| (e) between a daemon's read and its take, X is removed, or W reopens, or W's pass stops counting | `changePlan` |
| (f) Dispatch is down | `dispatchDown` |
| a failed round reopens X (owner 1) | `reopen` |
| X's agent ends without a report (owner 4) | `agentDies` |
| a check fails, or its agent ends without a report | `checkFail`, `checkDies` |

## Properties

| Property | Definition |
| --- | --- |
| P1 `p1` | No two live agents of X at once, across teams and attempts; no check has two live agents. |
| P1a `p1a` | No attempt of X has two live agents. |
| P2 `p2` | From the state, the fixed fault-free schedule `MOVE_LIST` (Dispatch up, crashed daemons restarting when RESTART is on, a person's releases when PERSON is on) reaches X done, X open, or X held by a team with a live agent, within 30 steps. |
| P3 `p3` | A report of an earlier grant changes nothing in Dispatch's result or holder. |
| P4 `p4` | Every take Dispatch grants is of a task in the current plan and ready at that moment. |
| P5 `p5` | Once Dispatch has accepted a failure on an attempt of X, no new check is taken on it. |

## Results

Run from this directory with Quint 0.35.0. Each scripted run is `quint test task_take_test.qnt --main=<module>`; each prints `ok <run>Test passed`.

| Rule removed | Module | What the run shows |
| --- | --- | --- |
| R-take | `task_take_test_no_take` | D1 holds X with a live agent; D2's take is granted too, and D2 launches: two live agents (P1 fails, P1a holds: attempts 1 and 2). When both takes arrive in one step, both are answered from the same state with the same attempt and Dispatch keeps the last writer, D2; CONFIRM stops D1's launch (P1 and P1a hold). |
| R-attempt | `task_take_test_no_attempt` | D1's agent reports; D1's team stops and releases X; D2 takes X under the same attempt number; D1's late report counts (P3 fails). |
| R-old | `task_take_test_no_old` | The same, with new attempts: the old attempt's report counts anyway (P3 fails). |
| R-idem | `task_take_test_no_idem` | D1's take is granted and the answer is lost: X is held by D1 with no agent, for good (P2 fails). |
| R-record | `task_take_test_no_record` | The daemon launches, crashes before recording, comes back and adopts; P1 and P2 hold. No property depends on R-record: Dispatch's record of the holder and attempt, with R-exist, covers it. |
| R-exist (check and key) | `task_take_test_no_exist` | D1's agent is live; D1 crashes and comes back and launches again: two live agents of attempt 1 (P1 and P1a fail). |
| R-exist key only | `task_take_test_no_exist_key` | D1 launches (in flight), crashes, comes back; the check sees no live agent while the launch is in flight, so it launches again; both start (P1 and P1a fail). The check cannot see an in-flight launch; the key is what keeps P1. |
| R-exist check only | `task_take_test_no_exist_check` | The same relaunch after a crash: the key starts no second agent (P1 and P1a hold). |
| R-seen | `task_take_test_no_seen` | D1 relaunches without having seen the first launch end: the key keeps one agent (P1 holds). |
| R-seen and the key | `task_take_test_no_seen_key` | The relaunch starts a second agent (P1 and P1a fail). |
| R-stop | `task_take_test_no_stop` | D1's team stops and releases X while its agent runs; D2 takes X and launches (P1 fails, P1a holds). |
| R-down | `task_take_test_no_down` | D1 launches on its own reading that X is open; D2 takes X properly and its launch is skipped because an agent of that attempt exists; D1's ungranted agent reports and counts (P3 fails). |
| R-plan (and R-ready) | `task_take_test_no_plan` | D1 reads; X is removed; D1's take is granted (P4 fails). |
| DSET | `task_take_test_no_dset` | X's attempt is done; K1 runs; D1 crashes; K1 fails X; K2 is taken by D2 on the failed attempt (P5 fails). |
| RID | `task_take_test_no_rid` | D1's take is granted and the answer lost; D1 crashes; a person releases X; D2 takes X and launches; D1 comes back and repeats its take: Dispatch brings back the old grant, and D1 launches (P1 fails). |
| CONFIRM | `task_take_test_no_confirm` | D1's take is granted, D1 crashes before the answer; a person releases X; D2 takes X and launches; D1 comes back and receives the old answer (granted, attempt 1); Dispatch goes down; D1 launches on its record (P1 fails, P1a holds). Random simulation found a variant: `quint run task_take_checks.qnt --main=task_take_person_restart --invariant=p1` on the model before CONFIRM gave a 22-step trace in which D2, released by a person while down, receives its queued grant after restart and launches attempt 1 while D1 runs attempt 2. |
| RESTART | `task_take_test_no_restart` | D1's take is granted; D1 crashes and never comes back: X is held with no agent for good (P2 fails). A check K1 of a failed round whose daemon is gone, after its agent ended without a report: the round cannot close and nothing can start K1 again. |
| PERSON-check | `task_take_test_person_nocheck` | D1 crashes while its agent runs; a person releases X; D2 takes X and launches (P1 fails). The same for a check: a person releases K1 while its agent runs; D2 takes K1 (P1 fails). |

With every rule (`task_take_test_all`, 12 passing; `task_take_test_person_restart`, 2 passing): the second take is refused; of two takes in one step only D1's is granted; the old report is ignored; a lost answer is adopted; no relaunch while the agent lives; an in-flight relaunch starts one agent; a stopped team's release waits for its agent; a take of a removed task is refused; a take after W's pass stopped counting is refused (with R-ready); a reopening keeps D1 as holder and starts attempt 2; after X's agent dies, D1 relaunches attempt 1 once it has seen the end; no new check is taken on a failed attempt while X's daemon is down; a repeated take after a person's release is refused; a stale grant answer received after a person's release is not launched.
With the page's rules only (`task_take_test_page`): a take after X was removed, or after W reopened, is refused; a take after W's pass stopped counting is granted (P4 fails; see "Open cases").
Without RESTART, with a person's release (`task_take_test_person`, 4 passing): the person releases X of a daemon that never came back, and P2 holds; the person cannot release while the old agent runs; the failed round whose check K1 lost its daemon finishes only after a person releases K1, D2 takes K1 and K1 reports (X then has attempt 2, still held by D1).

Random runs (`quint run task_take_checks.qnt --main=<instance> --invariant=<p> --seed=0x3570`), samples x steps:

| Instance | Result |
| --- | --- |
| `task_take_all_ready` (every rule and R-ready) | P1 `[ok]` 10,000 x 40; P2 `[ok]` 500 x 30; P1a, P3, P4, P5 `[ok]` 10,000 x 40 on the model before CONFIRM, which CONFIRM only restricts (it disables launches), so they carry over. `liveWitness` `[violation]`: an agent runs. |
| `task_take_all` (the page's rules) | P4 `[violation]`: the voided-input take of open case 1. |
| `task_take_person` (no RESTART, a person's release) | P1 `[ok]` 10,000 x 40; P2 `[ok]` 500 x 30. |
| `task_take_person_restart` | P1 `[ok]` 10,000 x 40 (before CONFIRM it was `[violation]`, the trace in the CONFIRM row above). |
| `task_take_no_confirm` | P1 `[violation]` |
| `task_take_no_plan` | P4 `[violation]` |
| `task_take_no_idem`, `task_take_no_restart` | P2 `[violation]` (1,000 x 20) |
| `task_take_no_take`, `task_take_no_exist` | P1 `[violation]` |
| `task_take_no_stop`, `task_take_no_dset`, `task_take_no_rid`, `task_take_person_nocheck` | not found at 10,000 x 40; the scripted runs show them. |

## Open cases

1. **The comparison in rule 8 does not give P4.** A test's or review's pass can stop counting without a new plan version and without a new attempt of the input. Trace (`task_take_test_page`, `voidedInputPassesComparisonTest`): D1 reads X (plan version 1, W attempt 0); W's pass stops counting, so X is no longer ready; D1's take names version 1 and W attempt 0, both unchanged, and is granted. Proposed rule (R-ready): Dispatch also checks at the take that the task is in the plan and ready; or a pass that stops counting changes something the take names.
2. **R-record adds nothing here.** With Dispatch recording the holder and attempt at the take, and the daemon acting on that record (R-idem) and the launch key (R-exist), a daemon that launches before recording breaks no property.
3. **The launch key is what keeps one agent per attempt.** The existence check cannot see a launch still in flight; without the key, a daemon that crashed with a launch in flight starts a second agent. With the key, the check, R-seen and the same-step take each matter to nothing in P1; they still save work.
4. **Two takes in one step without compare-and-set** are answered with the same attempt. Dispatch's holder is the last writer, so CONFIRM stops the other daemon's launch, and the launch key would start only one agent anyway. Without both, the two daemons would each believe they run X.
5. **A daemon that never comes back** keeps its tasks for good (`task_take_test_no_restart`). Owner (6): a person may release them after the old agents have ended; a release while an agent runs breaks P1, so the person must first check that the old agents have ended.
6. **A person's release needs CONFIRM.** A grant answer can wait in the queue of a daemon that is down; after a person releases its task, the daemon comes back, receives that answer, and records the start. Only the confirmation in rule 8 (the team still has the task) stops the launch. Rule 8 should say the confirmation is made in Dispatch at the launch, and that no launch happens while Dispatch cannot confirm.
