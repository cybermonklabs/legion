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

`task_take.qnt` states the take rule: `engine-design-md` version 5, and rules 4, 7 and 8 of `tasks-replace-steps-brief-md` version 9, with the INFRA-3570 owner's answers of 19:25Z, 19:31Z and 20:39Z. It needs none of the graph rules.
One task X with an input W, two daemons D1 and D2 (one team each), and two checks of X's work: K1, independent of X's authors, and K2, not. Dispatch holds X's holder, attempt, result and readiness revision, the newest confirmed launch number, unspent and fenced confirmations, grants by request id, the checks, the checks the plan names, and the waiting set of a failed round. Messages to and from Dispatch wait in queues while it is down.

## Rules

Each rule is a name in `RULES`; a mutant leaves one out.

| Rule | Text (brief version 9 unless named) | Reading in the model | Without it |
| --- | --- | --- | --- |
| R-take | "It refuses the take if ... another team has the task." | Dispatch grants a take only if nobody holds X (compare and set). | A second take is granted while X is held. |
| R-attempt | "A take by a team starts a new attempt. A reopening under rule 4 or 5 also starts one, and the team keeps the task." | Each new grant and each reopening starts a new attempt; the holder keeps X. | A take keeps the attempt number. |
| R-old | Page: "A report for an old attempt changes nothing." | A report counts only for X's current attempt. | Every report counts. |
| R-idem | "A repeated take returns the grant it made"; owner (3). | A daemon whose answer was lost adopts the attempt Dispatch records for it. | The daemon acts only on answers. |
| REV | "The take names ... one number: the task's readiness revision that the daemon read. ... It refuses the take if that number has moved." | The take names X's revision; Dispatch refuses it if the revision moved. Dispatch raises it when X leaves the plan, W reopens, W's pass stops counting, X is released, or a round closes. | Dispatch grants without comparing. |
| REVPASS | "Dispatch raises it when ... whether a pass that it needs still counts" changes. | A pass that stops counting raises X's revision. | It does not. |
| CONFIRM | "Just before each launch the daemon asks Dispatch to confirm that its team still has this attempt. ... If Dispatch cannot answer, nothing launches." | `confirm` is a Dispatch step that checks the holder and attempt, records the launch number as the attempt's newest, and keeps the confirmation as unspent until the agent starts. The daemon may pause between `confirm` and `launch`. | The daemon launches on its record, also while Dispatch is down. |
| R-exist | "A launch is keyed by task, attempt and launch number ... The saved start and the check that the agent exists only save duplicate work; the key is the safety rule." | `R-exist-key`: a second launch of a key starts no second agent. `R-exist-check`: no launch while an agent of that attempt lives. | Both off, or each alone. |
| R-seen | "If an agent ends without a report, the daemon uses the next launch number, only after it has seen that the earlier launch ended." | `seeEnd` raises the launch number only once the daemon's agents have ended. | The daemon moves to the next number without having seen the end. |
| NEWEST | "Only the newest launch may report, and repeating its accepted report returns the same receipt." | A report counts only if its launch number is the attempt's newest confirmed one. | An older launch's report counts. |
| R-stop | Page: "When a team stops, its tasks are open again once its agents have ended." | A stopped team releases X only when it has no live or launching agent. | It releases X at once. |
| R-down | "While Dispatch is down, running agents go on and no new one starts." | A daemon launches only on a recorded grant. | A daemon launches on its own reading that X is open. |
| RID | "A repeated take returns the grant it made, or says that the attempt is over; it never brings back a released task." | A repeated take of a released grant is refused. | It brings back the old grant and holder. |
| DSET | Rule 4: "In the same transaction that accepts the first failure, it fixes the set of checks to wait for ... From then on it refuses a take of a new check on those attempts, also when the daemon is down." | Dispatch fixes the set (confirmed, unreported checks on that attempt) when it accepts a failure, and refuses a take of a new check on it. | X's daemon fixes the set when it learns of the failure. |
| CORDER | "Dispatch handles that in the same order as failures and releases, so a confirmed check is in the set of rule 4 and an unconfirmed one is not." Rule 4: "A check that was taken but not confirmed cannot start on these inputs any more." | `checkLaunch` (confirm and start of a check) is refused on an attempt with an accepted failure unless the check is in its set. | A check taken before the failure is confirmed and starts after it. |
| RETAKE | Rule 4: "If a check in the set is released ... any team may take that same check again in the same round." "A replacement of a released check (rule 4) is not refused for the hold of its own round." | A released check of the set can be taken by any team. | The hold refuses it. |
| CANCELWAIT | Rule 4: "If it is cancelled, the round stops waiting for it"; owner (20:39Z): only the architect cancels, by a plan change. | `cancelCheck` removes the check from the plan and ends its agent; the round closes without it. | The round still waits for it. |
| CANCELNOPASS | Rule 4: "and that counts as no pass." | A cancelled check never counts for the merge. | A cancelled check counts as a pass. |
| INDEP | Rule 10: at the merge, every check the plan names must count, "and at least one must be independent of its authors." | `merge` requires every named check to have passed on the current attempt and an independent named check. | The independence half is not checked. |
| RESTART | Owner (6i): a crashed daemon comes back. | `restart` is a move. | A daemon may never come back. |
| PERSON | "If a daemon never comes back, only a person releases its tasks, and the release asks for evidence of two things: the old agents have ended, and the old daemon can start nothing more of what Dispatch had confirmed to it." | `personRelease` (X) and `personReleaseCheck` (a check). A person cannot tell a paused daemon from a dead one, so the release does not require the daemon to be down. `PERSON-check`: the old agents have ended. `FENCE`: no unspent confirmation of the old daemon; `fence` turns its unspent confirmations into fenced ones, whose launch starts nothing. | PERSON-check off: release while an agent runs. FENCE off: release while a confirmation is unspent. |

## Faults

| Case | Action |
| --- | --- |
| (a) both daemons take X in the same step | `takeBoth` |
| (b1, b2) a daemon crashes after Dispatch's yes and before the launch, or after the launch and before it learns the launch worked | `crash` |
| a daemon pauses between its confirmation and its launch | any interleaving between `confirm` and `launch` |
| (c) Dispatch's answer to a take is lost | `loseAnswer` |
| (d) the holding team stops while its agent runs | `stopTeam` |
| (e) X leaves the plan, W reopens, or W's pass stops counting | `changePlan` |
| (f) Dispatch is down | `dispatchDown` |
| a failed round reopens X | `reopen` |
| X's agent ends without a report | `agentDies` |
| a check fails, or its agent ends without a report | `checkFail`, `checkDies` |
| the architect cancels a check | `cancelCheck` |

## Properties

| Property | Definition |
| --- | --- |
| P1 `p1` | No two live agents of X at once, across teams, attempts and launches; no check has two live agents. |
| P1a `p1a` | No attempt of X has two live agents. |
| P2 `p2` | From the state, the fixed fault-free schedule `MOVE_LIST` (Dispatch up, crashed daemons restarting when RESTART is on, a person's fences and releases when PERSON is on) reaches X done, X open, or X held by a team with a live agent within 30 steps. |
| P3 `p3` | A report of an earlier grant changes nothing in Dispatch's result. |
| P4 `p4` | Every take Dispatch grants is of a task in the current plan and ready at that moment. |
| P5 `p5` | Once Dispatch has accepted a failure on an attempt of X, no check outside its waiting set starts on that attempt. |
| P6 `p6` | A waiting round can still close: the same fault-free run (with retakes of released checks of the set) empties the waiting set within 30 steps. |
| P7 `p7` | Only the newest launch of X's current attempt changes its result. |
| P8 `p8` | X merges only when every check the plan names passed on the current attempt and at least one named check is independent. |

## Results

Run from this directory with Quint 0.35.0. Each scripted run is `quint test task_take_test.qnt --main=<module>`; each prints `ok <run>Test passed`. The steps of each run are in `task_take_test.qnt`.

| Rule removed | Module | What the run shows |
| --- | --- | --- |
| R-take | `task_take_test_no_take` | D2's take is granted while D1's agent runs; D2 confirms and launches: P1 fails, P1a holds (attempts 1 and 2). Two takes in one step: the last writer, D2, holds X, and D1's confirmation is refused (P1 holds). |
| R-attempt | `task_take_test_no_attempt` | D1's agent reports; D1 stops and releases; D2 takes X under the same attempt number; D1's late report counts: P3 fails. |
| R-old | `task_take_test_no_old` | The same with new attempts: the old attempt's report counts: P3 fails. |
| R-idem | `task_take_test_no_idem` | The take is granted and the answer lost: X held with no agent for good: P2 fails. Random: `--main=task_take_no_idem --invariant=p2 --max-samples=3000 --max-steps=4` finds it in 4 steps. |
| R-exist (check and key) | `task_take_test_no_exist` | D1's agent lives; D1 crashes, comes back, confirms and launches again: two agents of attempt 1, launch 0: P1 and P1a fail. |
| R-exist key only | `task_take_test_no_exist_key` | The launch is in flight; D1 crashes, comes back, confirms and launches again; both start: P1 and P1a fail. |
| R-exist check only | `task_take_test_no_exist_check` | The same relaunch after a crash: the key starts no second agent: P1 holds. |
| R-seen | `task_take_test_no_seen` | D1 launches (in flight), moves to launch number 1 without having seen the end, confirms and launches; both start, under different keys: P1 and P1a fail. With launch numbers in the key, R-seen is a safety rule. |
| R-stop | `task_take_test_no_stop` | D1 stops and releases while its agent runs; D2 takes X and launches: P1 fails, P1a holds. |
| R-down | `task_take_test_no_down` | D1 launches on its own reading; D2 takes X; D1's ungranted agent reports and counts: P3 fails. |
| REV | `task_take_test_no_rev` | D1 reads, X is removed, D1's take is granted: P4 fails. Random: `--main=task_take_no_rev --invariant=p4 --max-steps=4`. |
| REVPASS | `task_take_test_no_revpass` | D1 reads; W's pass stops counting and X's revision stays; D1's take is granted: P4 fails. Random (4 steps): `[State 2] ready: False` `[State 4] ... badGrant: True; holder: D1`. |
| NEWEST | `task_take_test_no_newest` | D1's agent (launch 0) reports, but the report waits; D1 sees the end, confirms launch 1 and launches it; the launch-0 report then counts: P7 (only the newest launch reports) fails; P3 holds, since both launches belong to one grant. |
| DSET | `task_take_test_no_dset` | X's attempt is done; K1 runs; D1 crashes; K1 fails X; D2 takes and starts K2 on the failed attempt: P5 fails. |
| CORDER | `task_take_test_no_corder` | K1 runs; D2 takes K2 but has not confirmed it; K1 fails X; D2 confirms and starts K2 on the held attempt: P5 fails. |
| RID | `task_take_test_no_rid` | The answer is lost; D1 crashes; a person releases X; D2 takes and launches; D1 comes back and repeats its take; Dispatch brings back the old grant; D1 confirms and launches: P1 fails. |
| CONFIRM | `task_take_test_no_confirm` | A person releases X of a crashed D1; D2 takes and launches; D1 comes back, receives its queued grant, Dispatch goes down, and D1 launches on its record: P1 fails, P1a holds. |
| FENCE | `task_take_test_person_nofence` | D1 gets its confirmation and pauses; a person releases X (no agent of D1 lives); D2 takes, confirms and launches; D1 goes on and launches: P1 fails, P1a holds. |
| PERSON-check | `task_take_test_person_nocheck` | A person releases X while D1's agent runs; D2 takes and launches: P1 fails. The same for a check: K1 is released while its agent runs and D2 takes and starts it: P1 fails. |
| RETAKE | `task_take_test_no_retake` | K2 fails; K1 (in the set) loses its daemon and its agent; a person releases K1; no team may take K1 again: the round never closes (P6 fails). |
| CANCELWAIT | `task_take_test_no_cancelwait` | K2 fails while K1 runs; the architect cancels K1; the round still waits for K1 and never closes: P6 fails. |
| CANCELNOPASS | `task_take_test_no_cancelnopass` | The architect cancels K1, the only independent check; K2 passes; the cancelled K1 counts as a pass, and X merges: P8 fails. |
| INDEP | `task_take_test_no_indep` | The same cancel; the merge does not ask for an independent check; X merges with K2 alone: P8 fails. |
| RESTART | `task_take_test_no_restart` | D1's take is granted; D1 crashes for good: P2 fails. Random (4 steps). |

With every rule (`task_take_test_all`, 17 passing): the second take is refused; of two takes in one step one wins; the old report is ignored; a lost answer is adopted; no relaunch while the agent lives; an in-flight relaunch starts one agent; a stopped team's release waits for its agent; a take of a removed task is refused; **the take of the old `voidedInputPassesComparison` trace is now refused** (W's pass stops counting, X's revision moves, the take is refused, holder stays empty); a reopening keeps D1 as holder and starts attempt 2; after X's agent dies, D1 uses launch number 1 once it has seen the end; an older launch's report changes nothing; no new check starts on a failed attempt while X's daemon is down; a check taken but not confirmed cannot start after the failure; a round whose check K1 is cancelled closes (X gets attempt 2); the merge is blocked once the only independent check is cancelled; with both checks passed, X merges.
With a person's release (`task_take_test_person`, 3 passing; `task_take_test_person_restart`, 4 passing): the person releases X of a daemon that never came back, and P2 holds; the person cannot release while the old agent runs; a released check of the set is taken again by D2 in the same round, passes, and the round closes (X gets attempt 2, held by D1); a repeated take after a release is refused; a stale grant answer is not launched; an unspent confirmation blocks the release; after a fence, the paused daemon's launch starts nothing (one agent).

Random runs, `quint run task_take_checks.qnt --main=<instance> --invariant=<p> --seed=0x3570`, at `9bf4c74b`:

| Instance | Result |
| --- | --- |
| `task_take_all` (every rule of version 9) | P1, P1a, P3, P4, P5, P7, P8 `[ok]` at 10,000 samples x 40 steps; P2 and P6 `[ok]` at 500 x 30 (each state evaluates a 30-step run); `mergeWitness` `[violation]`: X merges. |
| `task_take_person` and `task_take_person_restart` | `task_take_person`: P1 `[ok]` 10,000 x 40, P2 and P6 `[ok]` 500 x 30. `task_take_person_restart`: P1 `[ok]` 10,000 x 40. |

## How the model represents "the old daemon can start nothing more"

Dispatch keeps each confirmation (daemon, attempt, launch number) as unspent until the agent of that launch starts. A person's release (FENCE) needs no unspent confirmation of the old daemon, as well as no live or launching agent of it. A person who cannot wait may `fence` the old daemon: its unspent confirmations become fenced, and the process layer starts nothing for a fenced confirmation. So a confirmed but unlaunched grant counts as a possible agent until it is spent or fenced, as the owner confirmed at 20:39Z.

## Open cases and proposed rules (brief version 9)

1. **The page asks for evidence but names no mechanism for it.** Rule 8 says the release "asks for evidence ... the old daemon can start nothing more of what Dispatch had confirmed to it", but a launch carries nothing that the launcher could check against a release, and Dispatch learns that a confirmation was used only if the launch is seen running. Proposed rule: each launch carries its confirmation (task, attempt, launch number, run); Dispatch keeps a confirmation until that launch is seen running; a person's release first fences the old run's unused confirmations, and the launcher starts nothing whose confirmation is fenced.
2. **Dispatch must learn the newest launch number.** "Only the newest launch may report" needs Dispatch to know the newest number. Proposed: the confirmation names the launch number, and Dispatch stores it as the attempt's newest.
3. **R-seen is a safety rule, not only a saver of work.** With the launch number in the key, a relaunch made before the end was seen starts a second agent under a new key, and the existence check cannot see a launch still in flight. Rule 8 says this already ("only after it has seen that the earlier launch ended"); the README of the earlier model said the key alone keeps P1, which is no longer true with launch numbers.
4. **A replacement of a released check must also pass the confirmation.** Rule 8 exempts the replacement's take from the hold of its own round; the confirmation (CORDER) needs the same exemption, or the replacement can be taken but never start. The model exempts checks of the set at both.
5. **The revision is raised on a release and when a round closes.** "Its owner" in the list of what raises the revision is read as the holder; the model raises X's revision when X is released and when a round opens a new attempt.
6. **The revision guards readiness only if the daemon takes what its snapshot shows ready.** A first version of this model let a daemon take X whatever its snapshot said; the random run of P4 (all rules) then found a take after X became not ready, with the revision read after that change, and Dispatch granted it. P4 holds once the take rests on the snapshot's readiness (rule 7's core) and Dispatch compares the revision. Rule 8 could say so: the take is made only for a task the snapshot shows ready, and the revision is the one of that snapshot.
7. **A repeated take must carry the revision saved with its request id.** Random simulation of P4 (all rules) found, in an earlier version of this model, a repeat that read the revision again: D1 sends a take (revision 0); X leaves the plan (revision 1); D1 crashes; the refusal is lost; D1 comes back, reads, and repeats its take under the same request id with revision 1; Dispatch grants a take of a task no longer in the plan (`quint run task_take_checks.qnt --main=task_take_all --invariant=p4 --max-steps=11`, 11 steps). Rule 8 says the daemon saves the request id first; it should say the revision is saved with it, and a repeat names the saved revision. The model now does so.
8. **Cancelling the last independent check blocks the merge with no way out in the model**: the model has no move that adds a check to the plan, so X never merges after that (P8 holds, as rule 10 wants).
