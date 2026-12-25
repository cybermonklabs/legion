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
| LOCK | Brief version 26, rule 13 (owner, 23:53Z): "Dispatch checks a plan for a loop of waits under the lock that `blocked_by` and parent edits already take (`lockIssueDependencyWrite`, `api/issue_parent.go`): first the lock, then the read of the plans, the check and the write in one transaction. This is for each plan version that changes a need, a wait or a merge mark. A take, a confirmation, a start and a report never take that lock." | Five graph edits (`graphEdit`): wI (B waits for the whole issue X), wX (Y waits for task B), nI (B needs A, inside I), bIX (I is blocked by X: I's tasks wait for X), pIX (I's parent becomes X: X is done only when I is). Each is one step: read the plans and links, check for a loop (LOOP), write. With A waiting for task Y, none forms a loop alone; the pairs wI and wX, bIX and wX, wI and pIX, and nI and wX do. | Each issue's own transaction checks its edit on the plans as it sees them (`editCheckAs`) and writes later (`editWriteAs`), with no line across issues. |
| LOCKCROSS (control, not a rule) | None: the lock limited to waits that name another issue, and to `blocked_by` and parent edits. | wI, wX, bIX and pIX take the lock; nI, a need inside one issue, is checked and written by its issue's own transaction. | |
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
| An architect, or a `blocked_by` or parent edit, adds one wait or link (rule 13). | `graphEdit`, and `editWrite` for an edit checked without the lock |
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
| Every rule stops those runs, and the owner's cases hold | `quint test task_graph_test.qnt --main=task_graph_test_all` | 18 passing, among them: R exits without a report while T has failed, R2 starts it again and A reopens (P3, P6); T names A and R names B, both reopen once with both reports; T and U fail while R runs, then R fails A and B, and A and B each reopen once with all three reports; the three CI runs above keep A at round 1 with every finding in its fix; and rule 13's runs below |
| P8 and P3 fail without LOCK (two edits in two issues at the same time) | `quint test task_graph_test.qnt --main=task_graph_test_no_lock` | `concurrentWaitEditsFormLoop`: I's transaction checks wI (no loop), X's checks wX (no loop), I writes, X writes: B -> X -> MX -> Y -> B. `blockedByAndWaitFormLoop`: bIX and wX the same way: Y -> B -> X -> MX -> Y. `waitAndParentFormLoop`: wI and pIX: B -> X -> I -> M -> ... -> J -> B. Each time P8 (no loop) and P3 (I merges) fail. An edit checked after the other was written is refused (`editAfterOtherWrittenRefused`). |
| With LOCK no pair forms a loop | `quint test task_graph_test.qnt --main=task_graph_test_all` | `lockedWaitEditsSecondRefused` (wI, wX), `lockedBlockedByThenWaitRefused` (bIX, wX), `lockedWaitThenParentRefused` (wI, pIX), `lockedNeedThenWaitRefused` (nI, wX): the first edit is written, the second reads it under the lock and is refused; P8 and P3 hold. `noEditSkipsTheLock`: no edit can be checked outside the lock. |
| P8 and P3 fail with the lock only for cross-issue waits and links (control) | `quint test task_graph_test.qnt --main=task_graph_test_lock_cross` | `inIssueNeedClosesLoop`: I's own transaction checks nI, B needs A (no loop: A -> Y); X's wX, Y waits for task B, takes the lock, reads the plans without nI, and is written (A -> Y -> B); I writes nI: A -> Y -> B -> A. `crossEditsStillRefused` (bIX, wX) and `inIssueNeedAfterWaitRefused` show the lock still works for the edits that take it. |
| Random runs of rule 13 (10,000 samples x 60 steps, `--seed=0x3570`) | `quint run task_graph_checks.qnt --main=<instance> --invariants <p...> --max-samples=10000 --max-steps=60` | `task_graph_all`: P8, P1, P2, P4, P5, P6, P7 together `[ok]`. `task_graph_no_lock`: P8 `[violation]` in 2 s. `task_graph_lock_cross`: P8 `[violation]` in 11 s. So the random runs can find these loops, and found none with LOCK. |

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

`task_take.qnt` states the take rule: `engine-design-md` version 5, and rules 4, 7 and 8 of `tasks-replace-steps-brief-md` version 21 (rule 8's two-step release, "Repeats and releases"), with the INFRA-3570 owner's answers of 19:25Z, 19:31Z, 20:39Z, 21:29Z and 21:31Z. It needs none of the graph rules.
One task X with an input W, two daemons D1 and D2 (one team each), and two checks of X's work: K1, independent of X's authors, and K2, not. Dispatch holds X's holder, attempt, result and readiness revision, the newest confirmed launch number of each attempt, grants by request id, the checks, the checks the plan names, and the waiting set of a failed round. Messages to and from Dispatch wait in queues while it is down.

## Rules

Each rule is a name in `RULES`; a mutant leaves one out.

| Rule | Text (brief version 17 unless named) | Reading in the model | Without it |
| --- | --- | --- | --- |
| R-take | "It refuses the take if ... another team has the task." | Dispatch grants a take only if nobody holds X (compare and set). | A second take is granted while X is held. |
| R-attempt | "A take by a team starts a new attempt. A reopening under rule 4 or 5 also starts one, and the team keeps the task." | Each new grant and each reopening starts a new attempt; the holder keeps X. | A take keeps the attempt number. |
| R-old | Page: "A report for an old attempt changes nothing." | A report counts only for X's current attempt. | Every report counts. |
| R-idem | "A repeated take returns the grant it made"; owner (3). | A daemon whose answer was lost adopts the attempt Dispatch records for it. | The daemon acts only on answers. |
| REV | "The take names ... one number: the task's readiness revision that the daemon read. ... It refuses the take if that number has moved." | The take names X's revision; Dispatch refuses it if the revision moved. Dispatch raises it when X leaves the plan, W reopens, W's pass stops counting, X is released, or a round closes. | Dispatch grants without comparing. |
| REVPASS | "Dispatch raises it when ... whether a pass that it needs still counts" changes. | A pass that stops counting raises X's revision. | It does not. |
| CONFIRM | "Just before each launch the daemon asks Dispatch to confirm that its team still has this attempt. The confirmation names the launch number, and Dispatch stores that as the attempt's newest launch. ... If Dispatch cannot answer, nothing launches." | `confirm` is a Dispatch step that checks the holder and attempt and stores the launch number as that attempt's newest. It gives the daemon a token; `launch` uses it. A paused launch keeps its token while the daemon does other things (`launchStale` lets an older token go on); a crash drops the daemon's tokens. | The daemon launches on its record, also while Dispatch is down. |
| AGENTASK | "Before an agent starts on a task message, its plugin asks Dispatch if that launch is still the attempt's newest and if the team still has the task. On a no, it does no work on that task. Until Dispatch answers, it does not start." Owner, 21:31Z: the ask is made before the task message reaches the agent; on a no, or with no answer, the agent never gets the message. | `ask` is the step that delivers the task message: Dispatch answers yes or no; only an agent with a yes can `work`, and any steps may come between the yes and the first work. An agent with a no does no work and exits (`quit`). | Agents work at once. |
| ASKNEWEST, ASKTEAM, ASKATTEMPT | Brief v17 (Main's wording, owner 21:31Z): "the question names the task, the attempt and the launch number, and Dispatch answers yes only if that attempt is the task's current attempt, that launch is its newest, and the team holds the task." | The three halves of the yes. | ASK-NOATTEMPT, the owner's earlier wording, leaves out ASKATTEMPT. |
| ASKWAIT | "Until Dispatch answers, it does not start." | No work without an answer. | An agent works without an answer while Dispatch is down. |
| R-exist | "A launch is keyed by task, attempt and launch number ... The saved start and the check that the agent exists only save duplicate work; the key is the safety rule." | `R-exist-key`: a second launch of a key starts no second agent. `R-exist-check`: no launch while an agent of that attempt lives. | Both off, or each alone. |
| R-seen | "If an agent ends without a report, the daemon uses the next launch number, only after it has seen that the earlier launch ended." | `seeEnd` raises the launch number only once the daemon's agents have ended. | The daemon moves to the next number without having seen the end. |
| NEWEST | "Only the newest launch may report, and repeating its accepted report returns the same receipt." | A report counts only if its launch number is the attempt's newest confirmed one. | An older launch's report counts. |
| R-stop | Rule 8: "**Open:** the task can be taken again, only after the agents of that attempt have ended, and that is looked at after the close. A daemon that stops closes first, then ends its agents, then opens." | A stopped daemon sends `close` (Dispatch applies it in `deliverClose` and answers; `receiveClose`), ends its agents (`endAgent`), takes a `look` (the live agents of the closed attempt at that moment), and sends `open` only after a look that found none. A crash loses the daemon's close, answer and look; after a restart it closes again (no change), looks and opens. A daemon that finds its team's attempt closed (after a crash, or after its issue was resumed) also finishes the release. | Mutant "open without a look": the daemon opens while its agent works. |
| CLOSE | Rule 8: "**Close:** from then on Dispatch answers no to every confirmation and every question about that attempt, and nobody can take the task yet." "Without the close as a step of its own, an agent can get its yes between the look and the release." | The look is taken only after Dispatch has applied the close (the daemon has its answer; a person has closed). From the close: `confirm` and `ask` about the closed attempt answer no; every take is refused (a repeated take says the attempt is over); a report of the attempt is history only (neither pass nor failure); X stays with its team until the open. A close sent again changes nothing (`resendClose` after a lost answer). | Mutant "look before the close": the look may come before Dispatch has applied the close. |
| CLOSETASK | Owner (22:39Z), after this model's trace: "the close is about the task and the team that holds it. Until the open, Dispatch answers no about every attempt of that task, and nothing (a reopening, a failed round, a resume) starts a new attempt of it." | While X is closed, `confirm` and `ask` answer no about every attempt of X; a reopening (`reopen`) or a round of rule 4 (`closeRound`) that names X starts no attempt: X is no longer done, and the finding is held for X's next attempt. | Brief version 21 as written: the no covers only the closed attempt, and a reopening or round starts a new attempt that the team still holds (open case 6). |
| FINDKEEP | Owner (22:39Z): "A reopening that arrives in between is not lost: after the open, the task is open for a new attempt, with those findings in its brief." | The open keeps the held findings. | Mutant: the open drops them. |
| FINDONCE | The same. | The take that starts X's next attempt puts the held findings in its brief and clears them. | Mutant: they stay held, and the next new attempt gets them again. |
| FINISH | Owner (23:12Z): "a daemon that finds a task of its team closed and not opened finishes the release. It looks once that task's agents have ended, then opens." | A daemon that finds its team's X (or check) closed and not opened, after a crash, closes again (no change), looks once the agents have ended, and opens, also when its issue was resumed. | Control: after a crash and a resume, nobody opens the task. |
| Check release by a stopping daemon | Owner (23:12Z): "A stopping daemon releases its checks the same way as its other tasks: close, end the agents, look, open." | `checkClose` (from then on the check's agents' asks say no and a report of it is history only), `checkEnd`, `checkLook`, `checkOpen`, under the same CLOSE and R-stop rules as X. A check's launch is a confirmation (`checkLaunch`, a token the daemon keeps) and a start (`checkStart`, the agent's ask: its team holds the check under the confirmed hold, and the check is not closed); the start may come after a pause, also after the close or the open. | The mutants of CLOSE and R-stop cover the check release too. |
| R-down | "While Dispatch is down, running agents go on and no new one starts." | A daemon launches only on a recorded grant. | A daemon launches on its own reading that X is open. |
| RID | "A repeated take returns the grant it made, or says that the attempt is over; it never brings back a released task." | A repeated take of a released grant is refused. | It brings back the old grant and holder. |
| DSET | Rule 4: "In the same transaction that accepts the first failure, it fixes the set of checks to wait for ... From then on it refuses a take of a new check on those attempts, also when the daemon is down." | Dispatch fixes the set (confirmed, unreported checks on that attempt) when it accepts a failure, and refuses a take of a new check on it. | X's daemon fixes the set when it learns of the failure. |
| CORDER | "Dispatch handles that in the same order as failures and releases, so a confirmed check is in the set of rule 4 and an unconfirmed one is not." Rule 4: "A check that was taken but not confirmed cannot start on these inputs any more." | `checkLaunch` (confirm and start of a check) is refused on an attempt with an accepted failure unless the check is in its set. | A check taken before the failure is confirmed and starts after it. |
| RETAKE | Rule 4: "If a check in the set is released ... any team may take that same check again in the same round." "A replacement of a released check (rule 4) is not refused for the hold of its own round." | A released check of the set can be taken by any team. Under rule 8 (version 21) a released check leaves the round at the open, so no free check stays in a set and RETAKE no longer changes a run. | The hold refuses it. |
| CANCELWAIT | Rule 4: "If it is cancelled, the round stops waiting for it"; owner (20:39Z): only the architect cancels, by a plan change. | `cancelCheck` removes the check from the plan and ends its agent; the round closes without it. | The round still waits for it. |
| CANCELNOPASS | Rule 4: "and that counts as no pass." | A cancelled check never counts for the merge. | A cancelled check counts as a pass. |
| INDEP | Rule 10: at the merge, every check the plan names must count, "and at least one must be independent of its authors." | `merge` requires every named check to have passed on the current attempt and an independent named check. | The independence half is not checked. |
| RESTART | Owner (6i): a crashed daemon comes back. | `restart` is a move. | A daemon may never come back. |
| PERSON | Rule 8: "For a daemon that never comes back, only a person closes, looks and opens." "After the close no agent can get a new yes, so a launch that was confirmed earlier starts no work, however late it goes on." | `personClose`, `personLook`, `personOpen` (X), and `personCloseCheck`, `personLookCheck`, `personOpenCheck` (a check), each a step of its own. A person cannot tell a paused daemon from a dead one, so X's close does not require the daemon to be down. A check's report after its close is history only, and the check leaves its round (rule 4) at the open: "a check of it that a round waits for (rule 4) leaves the round at the open". `PERSON-check`: the open only after a look, taken after the close (CLOSE), that found no agent of the closed attempt. The person's look is a premise outside the model: the model reads it from its own agent set. | Mutant "open without a look" (PERSON-check off): the person opens while an agent runs. |

## Faults

| Case | Action |
| --- | --- |
| (a) both daemons take X in the same step | `takeBoth` |
| (b1, b2) a daemon crashes after Dispatch's yes and before the launch, or after the launch and before it learns the launch worked | `crash` |
| a daemon pauses between its confirmation and its launch | any interleaving between `confirm` and `launch` (`launchStale`); the paused daemon's core may meanwhile see it lost X (`lost`) and take X again |
| (c) Dispatch's answer to a take is lost | `loseAnswer` |
| (c2) Dispatch's answer to a close is lost; the daemon sends the close again | `loseCloseAnswer`, then `resendClose` |
| (d) the holding team stops while its agent runs | `stopTeam` |
| (d2) a stop is undone: the issue is resumed | `resume` |
| (e) X leaves the plan, W reopens, or W's pass stops counting | `changePlan` |
| (f) Dispatch is down | `dispatchDown` |
| a failed round reopens X | `reopen` |
| X's agent ends without a report | `agentDies` |
| a check fails, or its agent ends without a report | `checkFail`, `checkDies` |
| the architect cancels a check | `cancelCheck` |

## Properties

| Property | Definition |
| --- | --- |
| P1w `p1w` | No two agents work on X at once, across teams, attempts and launches; no check has two live agents. The main property. |
| P1 `p1` | A measure, expected to fail under AGENTASK: no two live agent processes of X at once. |
| P9 `p9` | An agent works on X only while its team holds X. |
| P1a `p1a` | No attempt of X has two live agents. |
| P2 `p2` | From the state, the fixed fault-free schedule `MOVE_LIST` (Dispatch up, crashed daemons restarting when RESTART is on, a person's closes, looks and opens when PERSON is on) reaches X done, X open, or X held by a team with a live agent within 30 steps. A closed X held by a team with a live agent counts: that agent ends on its own, and P2 is checked again from the state after it ends. |
| P3 `p3` | A report of an earlier grant changes nothing in Dispatch's result. |
| P4 `p4` | Every take Dispatch grants is of a task in the current plan and ready at that moment. |
| P5 `p5` | Once Dispatch has accepted a failure on an attempt of X, no check outside its waiting set starts on that attempt. |
| P6 `p6` | A waiting round can still close: the same fault-free run (with retakes of released checks of the set) empties the waiting set within 30 steps. |
| P7 `p7` | Only the newest launch of X's current attempt changes its result. |
| P8 `p8` | X merges only when every check the plan names passed on the current attempt and at least one named check is independent. |
| P10 `p10` | Owner (22:39Z): no finding of a round that named X while X was closed is lost or delivered twice: it is still held, or exactly one new attempt's brief got it, and none got it twice. |

## Results

Run from this directory with Quint 0.35.0. Each scripted run is `quint test task_take_test.qnt --main=<module>`; each prints `ok <run>Test passed`. The steps of each run are in `task_take_test.qnt` (generated by the script kept with the session, see the commit message).

"Every rule" below is brief version 21's rules with CLOSETASK, FINDKEEP and FINDONCE (owner, 22:39Z); `task_take_all` has no person, `task_take_person_restart` adds one.

### Rule 8: the two-step release (brief version 21)

| Case | Module and run | Result |
| --- | --- | --- |
| A stop with a paused launch (open case 5), every rule | `task_take_test_all`, `stopPausedYesWaitsForLook`, `stopWithPausedLaunch`, `stopWithPausedLaunchThenD2` | D1 confirms launch 0 and pauses; D1's team stops; D1 sends its close; the paused launch goes on and its agent asks before Dispatch has applied the close: yes, and it works. The close is applied: the look cannot pass and the open cannot go while the agent lives. D1 ends it, looks, opens; D2 takes X and works. P1w and P9 hold. |
| The paused launch goes on after the open, every rule | `task_take_test_all`, `stopWithPausedLaunchAfterOpen`, `stopWithPausedLaunchAfterOpenThenD2` | D1 closes, looks (no agent), opens; the paused launch goes on; its agent asks about the closed attempt: no. P1w and P9 hold, also with D2 working. |
| A crash between the close and the open, every rule | `task_take_test_all`, `crashBetweenCloseAndOpen`, `crashBetweenCloseAndOpenThenD2` | As in the first case, D1's agent got its yes; the close is applied; D1 crashes (it loses its close, answer and look) and comes back, still stopped; it closes again (no change: the closed attempt and the over set stay as they were), cannot look while the agent lives, ends it, looks, opens; D2 works. P1w and P9 hold. |
| A person's release with a paused launch asking in each gap, every rule | `task_take_test_person_restart`, `personGapCloseLook`, `personGapLookOpen`, `personGapAfterOpen` | D1 confirms and pauses; a person closes; the launch asks between the close and the look, between the look and the open, or after the open (with D2 working): no each time. P9 holds; P1w holds. |
| A close whose answer is lost, every rule | `task_take_test_all`, `closeAnswerLostSentAgain`, `closeAnswerLostThenD2` | D1 closes; the answer is lost; D1 sends the close again; Dispatch's state does not change; D1 ends its agent, looks, opens; D2 works. P1w and P9 hold. |
| A stop undone between the close and the open, every rule | `task_take_test_all`, `resumedRetakeSaysOver`, `resumedTakesNewAttempt` | D1 stops and closes attempt 1; the issue is resumed; D1's agent reports (history only: X is not done); D1 repeats its take under the old request id: "the attempt is over"; D1 looks and opens; D1 takes X again as attempt 2 and works. P1w and P9 hold. |
| A late report of a closed attempt (item 4), every rule | `task_take_test_person_restart`, `lateReportIsHistory`, `lateReportTaskTakenAgain` | D1 crashes while its agent works; a person closes X; the agent reports; Dispatch drops the report as history (X not done). P2 holds: the person's look and open follow, and D2 takes X as attempt 2. |
| A late report of a closed check (item 4), every rule | `task_take_test_person`, `lateCheckReportIsHistory`, `lateCheckReportRoundCloses` | K2 fails, so the round waits for K1; D1 (K1's holder) crashes; a person closes K1; K1's only report arrives and is dropped as history. The round cannot close yet, but P6 holds: the look and open follow, K1 leaves the round at the open, and the round closes (attempt 2). |
| The released check leaves the round, every rule | `task_take_test_person`, `releasedCheckLeavesRound` | K1's agent dies; a person closes, looks and opens K1; the round closes without K1. |
| A failed round names a closed task (CLOSETASK, FINDKEEP, FINDONCE) | `task_take_test_all`, `roundOnClosedTaskStartsNoAttempt`, `roundOnClosedTaskHeldAtOpen`, `roundOnClosedTaskFindingOnce` | K2 fails and K1 passes; D1's team stops and closes X; the round closes while X is closed: no new attempt (attempt stays 1), finding 0 held; D1 looks and opens (finding still held); D2 takes X: attempt 2, whose brief gets finding 0 once; nothing held. P10 holds. |
| A reopening after the close (open case 6), every rule | `task_take_test_all`, `reopenAfterResumedStopRefused`, `reopenAfterResumedStopThenD2`; `task_take_test_person_restart`, `reopenAfterPersonCloseRefused`, `reopenAfterPersonCloseThenD2` | X is done. Daemon form: D1's team stops and closes; the issue is resumed; X is reopened: no new attempt (finding 0 held); D1 adopts the closed attempt and its confirmation is refused. Person form: a person closes; X is reopened: no new attempt; D1 moves to its next launch number and its confirmation is refused. After the look and the open D2 takes X as attempt 2, whose brief gets finding 0 once. P1w, P9 and P10 hold. |
| A stopping daemon's check with a paused launch, every rule | `task_take_test_all`, `checkPausedYesWaitsForLook`, `checkPausedReleased`, `checkPausedAfterCloseSaysNo`, `checkPausedAfterOpenSaysNo` | D1 confirms K1's launch and pauses; D2's K2 fails, so the round waits for K1. D1's team stops. If the paused launch starts before D1's close, its agent asks yes; after the close the look, the open and the round wait while it lives; D1 ends it, looks, opens; the round closes without K1 (attempt 2). If the launch starts after the close or after the open, its agent asks and gets no. P1w and P6 hold. |
| A crash between a check's close and open, every rule | `task_take_test_all`, `checkCrashBetweenCloseAndOpen`, `checkCrashThenRelease` | As above with K1's agent running; D1 closes K1, crashes (losing its close and look) and comes back still stopping; it cannot look; it closes again (no change), ends the agent, looks, opens; the round closes. P1w and P6 hold. |
| A late check report after the daemon's close, every rule | `task_take_test_all`, `lateCheckReportAfterDaemonClose`, `lateCheckReportRoundClosesAfterOpen` | K1's agent passes after D1's close: history only (K1 not done). The round cannot close yet; P6 holds; D1 looks and opens; the round closes without K1. |
| A crash and a resume between the close and the open (FINISH), every rule | `task_take_test_all`, `crashResumeFinishesRelease`, `crashResumeFinishesReleaseOpen`, `crashResumeFinishesCheckRelease` | D1 stops, closes X (or K1 in a waiting set), ends its agent, crashes, comes back, and its issue is resumed. It finds its team's task closed and not opened: it closes again (no change), looks, opens. P2 (X) and P6 (the round) hold. |
| The released check gives no pass (P8), every rule | `task_take_test_all`, `releasedCheckMergeWaits`, `releasedCheckRetakenThenMerge` | K2 passes; D1's team stops and releases K1 (close, end, look, open): K1 has no pass and nobody holds it, so X cannot merge. D2 takes K1 again, it passes, and X merges. P8 holds. |

### AGENTASK (brief version 17)

| Case | Module and run | Result |
| --- | --- | --- |
| The reviewer's trace, every rule | `task_take_test_person_restart`, `reviewerTraceAskSaysNo` | D1 confirms and pauses; a person releases X (D1 has no agent yet); D2 takes, confirms, launches, its agent asks yes and works; D1 goes on and launches; D1's agent asks and gets no. P1w holds; P1 fails (two processes until the refused agent exits). |
| The same team takes X again, every rule | `task_take_test_person_restart`, `sameTeamRetakeAskSaysNo` | D1 confirms launch 0 of attempt 1 and pauses; a person releases X; D1's core sees it lost X and takes X again (attempt 2), confirms, launches, its agent asks yes and works; the paused launch of attempt 1 goes on and its agent asks: attempt 1 is not X's current attempt, so no. P1w holds; P1 fails. |
| The same, owner's earlier wording | `task_take_test_ask_noattempt`, `sameTeamRetakeCloseSaysNo` | Under brief version 17 the ask checked only "launch 0 is attempt 1's newest" and "team D1 has X", and both agents worked (P1w failed). Under version 21 the person's close makes attempt 1 over, so the ask says no without the attempt check. P1w holds. |
| Through a reopening, every rule | `task_take_test_all`, `reopenShapeAskSaysNo` | D1's agent of attempt 1 works; D1 crashes and comes back and confirms launch 0 again, but the existence check stops that launch, so its token waits; the agent reports; X is reopened (attempt 2, D1 keeps it); D1 starts attempt 2 and its agent works; the waiting token of attempt 1 launches and its agent asks: no. P1w holds. |
| Through a reopening, owner's earlier wording | `task_take_test_ask_noattempt`, `reopenWorksTwice` | The same; the stale agent gets yes and works. P1w fails. |
| The gap between yes and first work, every rule | `task_take_test_person_restart`, `yesThenGapThenWork` | D1's agent gets its yes (and its message); D1 crashes and comes back; Dispatch goes down; the agent starts work. P1w holds. Random runs allow any interleaving in that gap (release, retake, reopen, Dispatch down, crash and restart): P1w `[ok]` (below). A release in the gap needs the agent to have ended (PERSON-check), and a retake or reopen leaves the agent's attempt stale but no other agent can get a yes for X while it lives: another team needs a release, and its own team waits for its agents before starting the next attempt. |

### Mutants

| Rule removed | Module | What the run shows |
| --- | --- | --- |
| CLOSE (mutant "look before the close") | `task_take_test_no_close` | A daemon: D1 confirms launch 0 and pauses; D1's team stops; D1 looks (no agent yet); the paused launch goes on and its agent asks before any close: yes, and it works; D1 closes and opens; nobody holds X while the agent works (P9 fails, `daemonLooksFirst`); D2 takes X and works (P1w fails, `daemonLooksFirstThenD2`). A person: the same with the person's look first (`personLooksFirst`, `personLooksFirstThenD2`). A daemon's check: D1 confirms K1's launch and pauses; D1 stops and looks at K1 (no agent); the paused launch starts and its agent asks yes; D1 closes and opens K1; D2 takes K1 and starts it: two agents of K1 (P1w fails, `daemonCheckLooksFirst`). |
| R-stop (mutant "open without a look", daemon) | `task_take_test_no_stop` | D1 stops and closes, and opens while its agent works; D2's agent works too (`openWithoutLook`). For a check: D1 stops, closes K1 and opens it while K1's agent runs; D2 takes and starts K1 (`daemonCheckOpensWithoutLook`). P1w fails. |
| FINISH (control) | `task_take_test_no_finish` | X: D1 stops, closes, ends its agent, crashes, comes back, and its issue is resumed: nothing closes again, looks or opens, so X stays closed for good, held by D1 with no agent (`crashResumeLeavesTaskClosed`). P2 fails. Check K1 in a waiting set: the same steps leave K1 closed in the set, and the round never closes (`crashResumeLeavesCheckClosed`). P6, the round property, fails. |
| PERSON-check (mutant "open without a look", person) | `task_take_test_person_nocheck` | A person closes and opens X while D1's agent works; D2 takes X and its agent works (`personOpensWithoutLook`). The same for a check: K1 closed and opened while its agent runs, taken and started by D2 (`personOpensCheckWithoutLook`). P1w fails. |
| CLOSETASK (brief version 21 as written) | `task_take_test_no_closetask` | Open case 6: X is done; a person closes X; X is reopened (attempt 2, D1 keeps X); D1 adopts attempt 2, confirms, launches, its agent asks yes and works; the person's look finds no agent of attempt 1 and the person opens: nobody holds X while the agent works (P9 fails, `reopenAfterPersonClose`); D2 takes X and works (P1w fails, `reopenAfterPersonCloseThenD2`). The same through a stop, close, and resume of D1 (`reopenAfterResumedStop`, `reopenAfterResumedStopThenD2`). |
| FINDKEEP (mutant: the open drops the findings) | `task_take_test_no_findkeep` | The failed-round trace above up to the open: nothing held, nothing delivered (`openDropsFinding`). P10 fails. |
| FINDONCE (mutant: delivered twice) | `task_take_test_no_findonce` | The failed-round trace: D2's attempt 2 gets finding 0 once (`findingOnceAtFirstTake`, P10 holds); D2's team stops, closes, looks and opens; it is resumed and takes X as attempt 3, which gets finding 0 again (`findingDeliveredTwice`). P10 fails. |
| AGENTASK | `task_take_test_no_agentask` | The reviewer's trace with agents working at once: D1's late agent works beside D2's. P1w fails. |
| ASKATTEMPT (the owner's earlier wording) | `task_take_test_ask_noattempt` | Through a reopening (no release involved), above: P1w fails. After a person's release the close covers it (above). |
| ASKTEAM | `task_take_test_no_askteam` | The owner's order (22:12Z): D1 confirms launch 0 and pauses; a person releases X and nobody takes it; D1 launches and its agent asks. Under brief version 17 the release left attempt 1 current, so without the team check the answer was yes: P9 failed (`ownerOrderWorksUnheld`), then P1w (`ownerOrderThenD2BothWork`). Under version 21 the close alone is enough: it makes attempt 1 over, so the ask says no without the team check, and P9 and P1w hold (`ownerOrderCloseSaysNo`, `ownerOrderThenD2CloseSaysNo`). ASKTEAM stays in the all-rules set (owner, 23:12Z): it costs nothing and is a second guard if a close is ever missed. In the reviewer's order the attempt check says no too (`reviewerTraceAttemptCatches`). |
| ASKTEAM and ASKATTEMPT | `task_take_test_no_askteam_attempt` | The reviewer's trace: under version 17 both worked (P1w failed); under version 21 the close says no (`reviewerTraceCloseSaysNo`). P1w holds. |
| ASKNEWEST, R-seen on | `task_take_test_no_asknewest` | No second launch of an attempt can exist while the first lives (R-seen). P1w holds. |
| ASKNEWEST and R-seen | `task_take_test_no_asknewest_seen` | D1 launches (in flight), moves to launch 1 without seeing the end, confirms and launches; both start and both get yes. P1w fails. |
| ASKWAIT | `task_take_test_no_askwait` | The reviewer's trace with Dispatch down when D1's late agent starts: it works without an answer. P1w fails. |
| R-seen | `task_take_test_no_seen` | With the existence check on: the daemon moves to launch 1 without having seen launch 0 end, but the check sees launch 0 alive and refuses the launch (`ownerTraceCheckSeesLaunch0`, also after a crash). With launch 0 still in flight, both start and the older asks and gets no (`nextLaunchUnseen`): P1w holds, P1 fails. |
| R-seen and a missing existence check | `task_take_test_no_seen_check` | The owner's trace (22:12Z): launch 0 of attempt 1 asks yes and works; the daemon decides it ended without seeing it (directly, or after a crash and restart: agents survive a daemon crash, `crashed` changes only up, view, pending, launched and tokens); it confirms launch 1 of the same attempt; the existence check misses launch 0 (`R-exist-check` off stands for a wrong process reading); launch 1 asks: current attempt, newest launch, team holds X: yes; both work (`ownerTraceBothWork`, `ownerTraceAfterCrashBothWork`). P1w and P1a fail. The ask cannot stop launch 0, which asked before launch 1 was confirmed and never asks again. |
| CONFIRM | `task_take_test_no_confirm` | A person releases X of a crashed D1; D2 works; D1 comes back with a stale grant and launches while Dispatch is down; its agent gets no answer and does not work. P1w holds; P1 fails. |
| R-down | `task_take_test_no_down` | D1 launches without a grant; D2 takes X; D1's agent asks and gets no. P1w and P3 hold (under v9 this broke P3). |
| R-take | `task_take_test_no_take` | D2's take is granted while D1's agent works; both work. P1w fails. |
| R-exist (check and key) | `task_take_test_no_exist` | After a crash D1 launches launch 0 again; both agents of attempt 1, launch 0, get yes. P1w and P1a fail. |
| R-exist key only | `task_take_test_no_exist_key` | An in-flight launch is repeated after a crash; both start and get yes. P1w and P1a fail. |
| R-exist check only | `task_take_test_no_exist_check` | The key starts no second agent. P1w holds. |
| RID | `task_take_test_no_rid` | A repeated take after a person's release brings back the old grant (holder D1, attempt 1) while D2's agent works: P9 fails (`retakeBringsBackRelease`). Attempt 1 is over, so D1 cannot confirm: under version 17 D1's agent also worked (P1w failed); under version 21 it does not get that far. |
| R-attempt, R-old | `task_take_test_no_attempt`, `task_take_test_no_old` | Under version 17 a late report of an earlier grant counted (P3 failed). Under version 21 every release closes the attempt, and a report of a closed attempt is history only: P3 holds without either rule (`oldReportHistoryAfterClose`). |
| R-idem | `task_take_test_no_idem` | A lost answer strands X. P2 fails. |
| REV, REVPASS | `task_take_test_no_rev`, `task_take_test_no_revpass` | A take of a removed or no-longer-ready task is granted. P4 fails. |
| NEWEST | `task_take_test_no_newest` | An older launch's report counts. P7 fails. |
| DSET, CORDER | `task_take_test_no_dset`, `task_take_test_no_corder` | A check starts on a held attempt. P5 fails. |
| RETAKE | `task_take_test_no_retake` | Under version 17 the round never closed (P6 failed). Under version 21 the released check leaves the round at the open, so the round closes without RETAKE: P6 holds (`releasedCheckLeavesRound`). |
| CANCELWAIT | `task_take_test_no_cancelwait` | The round never closes. P6 fails. |
| CANCELNOPASS, INDEP | `task_take_test_no_cancelnopass`, `task_take_test_no_indep` | X merges with no independent named check. P8 fails. |
| RESTART | `task_take_test_no_restart` | A daemon that never comes back strands X. P2 fails. |

With every rule (brief version 21 and the owner's rules of 22:39Z and 23:12Z): `task_take_test_all` 47 passing, `task_take_test_person` 5 passing, `task_take_test_person_restart` 14 passing.

Random runs, `quint run task_take_checks.qnt --main=<instance> --invariants <p...> --seed=0x3570`. Brief version 21 with CLOSETASK, FINDKEEP and FINDONCE:

| Instance | Result |
| --- | --- |
| `task_take_all` | P1w, P9, P10, P1a, P3, P4, P5, P7, P8 together `[ok]` at 10,000 samples x 40 steps (142 s). P2 and P6 `[ok]` at 500 x 30 (run before `settled` counted a closed X held with a live agent; that change only adds settled states, so the pass carries over). |
| `task_take_person_restart` | P1w, P9, P10 `[ok]` at 10,000 x 40. |
| `task_take_person` | P1w, P9, P10 `[ok]` at 10,000 x 40; P2 and P6 `[ok]` at 500 x 30. With the earlier, stricter `settled`, P2 `[violation]` here (a person closes while D2's agent has its yes; no fault-free step ends a working agent), which is why `settled` counts that agent; it also shows the P2 check can fire. |

Controls, the same runs on mutant instances (10,000 x 40), to show what these random runs can and cannot see:

| Instance | Result |
| --- | --- |
| `task_take_no_close` | P9 `[violation]` in under a second: a person looks just after D1's grant; D1 confirms, launches, its agent asks yes; the person closes and opens; the agent works while nobody holds X. |
| `task_take_no_stop` | P9 `[violation]` in 12 s (the daemon opens while its agent works). P1w `[ok]`: random runs did not also bring D2 to work in that window. |
| `task_take_person_nocheck` | P1w `[ok]`: random runs did not bring a second team to work after an early open. |
| `task_take_no_closetask` | P9 and P1w `[ok]`: random runs did not reach open case 6 (it needs a done X, a close, and a reopening, then an adopt, a launch and a yes, in that order). Only the scripted runs show it. |
| `task_take_no_findkeep`, `task_take_no_findonce` | P10 `[ok]`: random runs did not reach a round that closes while X is closed. Only the scripted runs show these mutants. |

So the random `[ok]` for P9 and P10 above says nothing about shapes as long as open case 6 or the held findings; the scripted runs are the evidence for those.

The same runs on the model of `3900e84e` (brief version 17, single-step release; P9 then broke, open case 5):

| Instance | Result |
| --- | --- |
| `task_take_all` (every rule of version 17) | P1w, P1a, P3, P4, P5, P7, P8 `[ok]` at 10,000 samples x 40 steps; P2 and P6 `[ok]` at 500 x 30; `mergeWitness` `[violation]`: X merges. P1 `[ok]` at 10,000 x 40 too: random runs did not reach the paused-launch traces in which P1 fails; the scripted runs above show those. |
| `task_take_person_restart` | P1w `[ok]`, P1 `[ok]`, at 10,000 x 40. |
| `task_take_person` | P1w `[ok]` at 10,000 x 40; P2 `[ok]` at 500 x 30; P6 `[ok]` at 500 x 30. |

## Premises outside the model

- A person's evidence that the old agents have ended is a premise outside the model: the model checks it against its own set of agents (`PERSON-check`). If that evidence is wrong, the release breaks P1w (`task_take_test_person_nocheck`).
- The ask is made before the task message reaches the agent (owner, 21:31Z), so "an agent that got no does no work" is modelled as an agent that never received the message.

## Open cases and proposed rules (brief version 21)

1. **The ask must name the attempt** (adopted in v17). Without it, a paused launch of an older attempt of the same team gets a yes: after a person's release and a retake by the same team, or after a reopening when a re-confirmed launch of the old attempt was left waiting. Both traces are above.
2. **The team check is a safety rule** (corrected after the owner's trace of 22:12Z). Under version 17 a release did not end the attempt, so between a release and the next take the released attempt was still current: an agent asking then passed the attempt and launch checks. Version 21's close ends the attempt, and the owner's order now holds without ASKTEAM (mutants table); ASKTEAM stays in the rules.
3. **R-seen, or a correct existence check, is a safety rule for P1w** (corrected after the owner's trace of 22:12Z). The ask stops an older launch only if it asks after the newer one was confirmed; a launch that already works never asks again. If the daemon moves to the next launch number without having seen the earlier launch end, and its existence check misses the live agent, two agents of one attempt work. The launch key does not cover it, because the new launch has a new number.
5. **A stop with a paused launch** (found at 22:19Z by a random run of P9 under brief version 17). D1 confirms launch 0 and pauses; D1's team stops and D1 releases X (no agent yet); the paused launch goes on and its agent asks before Dispatch applies the release, so it gets yes and works; the release is applied (P9 fails); D2 takes X and its agent works (P1w fails). Closed by rule 8's two-step release in version 21 (results above).
6. **The close must cover the task, not only the attempt** (found 22:38Z; adopted by the owner as CLOSETASK, 22:39Z). Brief version 21 says Dispatch answers no "about that attempt"; a reopening or a failed round that arrives after the close starts a new attempt that the team still holds, its agent gets a yes, and the look (of the closed attempt) and the open release X while that agent works: P9, then P1w, fail (`task_take_test_no_closetask`). With CLOSETASK nothing starts a new attempt of a closed task, and the round's findings wait for the next attempt (P10).
4. **A daemon's paused launch can outlive its own loss of the task.** The model lets the daemon's core see that it lost X and take X again while a launch of the old attempt is still pending; only the ask stops that launch's agent. The brief could say that a daemon that sees it lost a task drops its pending launches of that task, which saves the extra process.
7. **Who finishes a release after a crash and a resume** (answered by the owner, 23:12Z: rule FINISH). A daemon that crashes between the close and the open loses its close, answer and look; if its issue was resumed meanwhile, it is no longer stopping, and without FINISH nobody opens the task (`task_take_test_no_finish`: P2 fails for X, P6 for a check in a waiting set). With FINISH it closes again (no change), looks once the agents have ended, and opens (`crashResumeFinishesRelease`, `crashResumeFinishesReleaseOpen`, `crashResumeFinishesCheckRelease`).
8. **A stopping team's checks** (answered by the owner, 23:12Z): a stopping daemon releases its checks like X: close, end the agents, look, open. Modelled; the results and the mutants are in the tables above.
9. **"Leaves the round at the open"** (confirmed by the owner, 23:12Z): the check leaves the waiting set at the open and the round closes without it. It gives no pass, so the merge still waits for that check, and a team can take it again after the open (`releasedCheckMergeWaits`, `releasedCheckRetakenThenMerge`: P8 holds). RETAKE no longer changes a run.
