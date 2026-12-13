# background-hold.sh

- `background-hold.sh`

  a phase task a claim's reported background work holds is named on the held claim's record, the holder is told once for each hold, and a report that says no background work runs makes each claim it held decide its task at once, driven on the rig `live-rig-smoke.sh` proves, each pane answered by the driver's own scripted stand-in, which has it start a real `async` bash job or a real `task` subagent:
  `hold-named` reads the hold through the plugin's own daemon client, its holder's role, kinds and report time, gone once the holder's report says nothing runs while another turn holds the task, and served without the hold to the client of the contract before the hold's entry;
  `holder-told` reads one plain message on the holder's role topic for each hold, none more for a later decision, a daemon restart or a refreshed report, one more for a replacement holder at unchanged kinds, changed kinds at the same holder and a hold that comes back, and none for a turn whose report is owed;
  `clear-resends` posts each report as the claim's session, with no turn, observation sweep or probe in the window, and reads one decision line within 5 s of the clearing report's receipt, naming each claim it held, each of which is sent its task or logged held by the gate that still holds it.
  With no argument it runs every case and each case's negative control, the same driver over the tree of the commit before the change, which must fail at each case's first row.
  The daemon runs inside the driver's process and its runtime adopts no working copy, so the proof claims nothing about jj's adoption of the shared working copy.
  Needs an Oh My Pi (`LEGION_OMP_PATH`), `git`, `jj` 0.38 or later and `bun`; no cluster, no container and no tmux.
  Run it on `e2e.yaml`'s hosted runner or in a `builds` Job, never in an issue pod, whose memory the issue's roles share.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/background-hold.sh     # → "background hold e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

The live proof that a phase task a claim's reported background work holds is named on the held claim's record, that the holder is told once for each hold, and that a report saying no background work runs makes each claim it held decide its task at once.
It runs on the rig [`RIG.md`](../../../packages/daemon/internal/daemon/RIG.md) describes, the one `live-rig-smoke.sh` proves, with the drivers of `internal/daemon/background_hold_live_test.go` (`-tags e2e`), one test for each case, every pane's turns answered by the driver's own scripted stand-in (`rigModelStandin`), which has a pane start a real `async` bash job or a real `task` subagent.
Each held task is a real phase task, queued through `workflow.StartOrOwe` once the work that is to hold it is reported, so its send reaches the adoption gate and meets the hold.
State and record are read through [`background-hold-client.ts`](../background-hold-client.ts), the plugin's own daemon client (`createLegionDaemonClient`) and its own parsers, so a field the parser drops is a field the proof does not see.

The proof's boundary: the daemon is `run`, the function `legion start` calls, inside the driver's process, and the rig's runtime adopts no working copy (`localRuntime.AdoptWorkingCopy` is nothing to do).
So the proof reads the hold, the holder's message and the clear's decision, and claims nothing about jj's adoption of the working copy an issue's roles share.
The unrelated-report row observes no decision log, no prompt and an unchanged hold; it does not count scheduled internal events.
The lower-level `TestAClearingReportPostsADecisionToEveryClaimItsHoldHeld` in `packages/daemon/internal/daemon/background_hold_clear_test.go`, including `a claim with no hold does not decide`, separately tests that feed boundary.

Its inputs are `live-rig-smoke.sh`'s, with `BACKGROUND_HOLD_EVIDENCE_DIR` for the evidence directory, and no model key: every pane takes the stand-in, and [`lib/live-rig.sh`](./lib/live-rig.md#liblive-rigsh) refuses a stand-in run that names a key.
It needs `git`, `jj` 0.38 or later, `awk`, `tar`, `python3` and `bun` (after `bun install --frozen-lockfile` at the checkout's root) beside `go`; no cluster, no container and no tmux.
The hosted runner runs it, and this starts one run of its row at a branch's head:

```sh
gh workflow run e2e.yaml -R cybermonklabs/legion --ref <branch> -f script=background-hold
```

Its row's 120-minute limit is provisional until a hosted run measures the six runs it makes.

With no argument the script runs itself again, in a child process with an evidence directory of its own under `BACKGROUND_HOLD_EVIDENCE_DIR`, once for each case on the checkout and once for each case's negative control.
It prints `ok <case>` for each case whose run passed and `ok <case>-control` for each control that failed where it must, and its last line is `background hold e2e: PASS …` only when all six hold.
`--case <case>` runs one case on the checkout, and `--case <case> --control-commit <sha>` that case's control.

A control takes the tree of the script's `baseline`, the commit before the change, which is the head of `main` the branch last merged, fetched one commit deep as `lib/live-rig.sh`'s `live_rig_fetch` fetches a pin, with its own `bun install --frozen-lockfile`.
Over it the script lays the drivers, the rig files they change, the untagged reader `rig_role_message_test.go` and the client.
No production file of the change is laid: the daemon, `legion` and both plugins are that commit's.
The driver names no symbol the change adds, reading it only as wire JSON, log records and stored messages, so it builds there.
A control's own run expects its driver to fail, so its last line says only that the driver ran.
The run with no argument then reads the control's `proof.log`: the driver ran its test, unskipped, and failed; its first step began, and failed first at the assertion below, whose own line stands inside that step's output; and `listener.txt` names this checkout's pins.
A control that stops at a build, a pin check, a sign-in, a skip, a pattern that matched no test, its setup or any other assertion fails the run.

| case | first step | its control fails at |
| :--- | :--- | :--- |
| `hold-named` | `the-testers-async-job-is-named-on-the-implementers-task` | `pending-hold`: the implementer's pendingTask names no hold |
| `holder-told` | `the-testers-async-job-tells-the-tester-once` | `one-message`: no message for the hold reaches any role topic |
| `clear-resends` | `a-clearing-report-sends-the-held-task` | `decision-line`: no decision line comes within the window |

Each case's first step reads the daemon's line that its task holds on background activity before its own assertion, so a task that never reached the hold fails at `gate`, which no control may.

`hold-named` seeds an implementer and a tester of one issue and an implementer of another.

| step | read back as |
| :--- | :--- |
| `the-testers-async-job-is-named-on-the-implementers-task` | the tester's job is reported, the implementer's phase task meets the hold (`gate`), and through the client's `read_state` (`pending-hold`) and `read_record` (`record-hold`) its pendingTask's `backgroundHold` names `tester`, `[async-job]` and the stored report's time |
| `the-implementers-own-subagent-is-named-on-its-own-task` | the other implementer's own subagent holds its own task (`gate`), and both reads name `implementer` and `[subagent]` (`own-hold`) |
| `a-cleared-hold-leaves-the-task-to-another-turn` | the job ends, its result's turn of Oh My Pi's own is held, the tester's report that nothing runs is stored (`cleared-report`), the task stays pending (`still-pending`) with no hold in it (`hold-gone`), and goes after that turn ends (`sent-after-turn`) |
| `an-older-client-is-served-the-task-without-the-hold` | with the second hold standing (`hold-stands`), the client of the tree of the commit this change began from (the script's `older_client`), `BACKGROUND_HOLD_OLDER_CLIENT_ROOT`, states a contract below the hold's entry (`older-contract`), parses both reads (`older-parse`), and the body served it holds the pendingTask without `backgroundHold` (`older-served`) |

`holder-told` seeds an implementer and a tester of a first issue, an implementer of a second, an implementer and a tester of a third, and an implementer, a tester and a planner of a fourth.
Each step first reads the live holder of the role it reads (`role-holder`), and then the plain messages the listener stored for that session (`storedFor`, read with the untagged `roleMessageIn`), counting those published to the role's topic about the issue.
The fourth issue keeps holder replacement separate from the first issue's refresh, changed-kinds and re-entry rows.
Its tester's real async job holds the implementer's phase task before the planner starts a second real async job.
Both report only `async-job` before the tester's job ends, so the planner's overlapping job keeps the task held throughout the switch.
The async jobs have no command deadline: their marker files end them, and fixture teardown stops any that remain.

| step | read back as |
| :--- | :--- |
| `the-testers-async-job-tells-the-tester-once` | the task meets the hold (`gate`); one message comes, and no second in 30 s (`one-message`), opening `Your background work (async-job) holds the implementer's implementing task of <issue> since ` and ending with what ends the wait (`message-words`); its stored bytes are kept as `stored-background-hold-message.json` |
| `later-decisions-and-a-restart-tell-nothing-more` | three more observations reach the daemon (`decided-again`), the daemon restarts and decides the task again (`decided-after-restart`), and no message comes (`no-second-message`) |
| `a-refreshed-report-tells-nothing-more` | the driver posts the tester's report again as its session, newer and with the same kinds, and the store holds it (`refreshed`); two more observations decide the task again (`decided-again`), its hold keeps the episode and the start it had (`same-episode`), and no message comes (`no-second-message`) |
| `a-replacement-holder-at-the-same-kinds-is-told-once` | the tester and planner hold their roles as different live worker sessions (`different-sessions`, `same-sessions`); with both reporting only `async-job`, the task is still held by the tester (`initial-holder`, `same-kinds`); once the tester's job ends, the same delivery and `queuedAt` stay pending and no prompt for that delivery was sent (`same-task`), both client reads name the planner with unchanged kinds (`replacement-holder`), one new message reaches the planner's live role topic after the switch (`replacement-message`), and no new matching message reaches the tester's (`former-holder-not-told`); the message's stream sequence and stored time are kept in the step's output |
| `new-kinds-tell-the-holder-once-more` | before the change the client's read names the tester's `async-job` hold (`premise`); the tester's subagent joins its job and the report names exactly `async-job, subagent`; the same delivery and `queuedAt` stay pending with no prompt sent (`same-task`), both client reads name the tester's hold with the new kinds, the tester retains the same live worker session (`same-holder`), and one message names both kinds (`new-kinds-message`) |
| `a-hold-that-clears-and-comes-back-tells-once-more` | under the turn the job's result starts, the hold leaves the task (`hold-gone`); that turn starts a second job and stays open until the job's report is stored (`returned`), and one new message comes (`one-new-message`); the task under the hold is the one first queued, never sent between (`same-task`), and its hold starts at the second job's report (`new-episode`) |
| `the-implementers-own-subagent-tells-it-its-own-work-holds-its-own-task` | one message to the implementer opens `Your own background work (subagent) holds your own implementing task of <issue> since ` (`own-message`) |
| `a-turn-whose-report-is-owed-holds-for-the-grace-and-tells-nothing` | the daemon's front leaves the tester's reports unanswered over a turn's end; the task holds for `waiting for activity after a turn` (`awaiting-gate`) with no hold recorded (`no-record`), goes once the grace has passed (`sent-after-grace`), and no message comes (`no-message`) |

`clear-resends` seeds an implementer, a tester and a planner of one issue, and an implementer and a tester of another, sets the runtime's observation period and the daemon's probe interval to 2 hours, and has each holder run a real job for the whole run, so a turn a hold's notice starts reports work as the posted report did.
The other turn of its third row is the planner's, since a reviewer launches only at a recorded pull request's head and the rig's issues record none.
Every report that holds or clears is posted by the driver as the claim's session, through the client's `activity`, with the registration answer the daemon's front keeps in memory alone, once every worker is idle and past its last turn's report grace.
Each hold's notice starts a turn of its holder's own; a step waits for every notice its holds send, then for the end of the turn after the last of them, and then for that turn's report grace before it posts the clearing report.
Each window, from the clearing report to what the step reads, holds no turn's start or end on the relay, no observation or probe of the issue's claims, and no claim route a pane posted (`quiet-window`).

| step | read back as |
| :--- | :--- |
| `a-clearing-report-sends-the-held-task` | the tester's posted report holds the implementer's task (`gate`); within 5 s of the clearing report's receipt one decision line names the tester, the receipt and the implementer (`decision-line`), and the task is sent within 5 s of the receipt (`sent-within`), after the line (`decision-before-send`) |
| `one-clearing-report-decides-both-claims-it-held` | the implementer's posted report holds its own task and the tester's (`gate`); one decision line names both (`both-named`), and within 5 s each is sent or logged held by the other's turn or send (`each-decided`) |
| `a-clear-under-another-turn-decides-and-the-task-goes-at-its-end` | with the planner's turn held open, the decision line names the implementer (`decision-line`), the daemon logs the turn holding the task and sends nothing (`not-sent`), and the task goes once that turn ends (`sent-at-turn-end`) |
| `a-report-of-a-claim-that-held-nothing-decides-nothing` | the implementer's own report that nothing runs logs no decision line in 6 s (`no-decision`), sends no claim anything and leaves the hold (`nothing-decided`) |

The rig seams these drivers add, each an option that leaves the rig as it was where a proof sets none: the scripted stand-in (`rigOptions.scripted`), the daemon's front (`rigOptions.daemonFront`, `rigDaemonFront`), the runtime's observation period with its counts of observations and probes (`rigOptions.observeEvery`, `localRuntime.observations`), a seed of several roles of one issue (`rigSeed.others`) with a phase task queued after the boot (`rig.queuePhaseTask`), and the relay's record of each turn's start and end and of each prompt's delivery.
`BACKGROUND_HOLD_EVIDENCE_DIR` keeps one directory for each run, `hold-named` to `clear-resends-control`, each with what [`lib/live-rig.sh`](./lib/live-rig.md#liblive-rigsh) lists, the tree's fetch and install logs, and `run.log`, its whole output.
An active-connection wait in `proof.log` after the final step is a fixture teardown defect, even when the assertions pass: pane clients must stop before their API proxy closes.
`holder-told`'s directory holds `stored-background-hold-message.json`, the listener's stored bytes of the first hold message; the committed copy, `packages/daemon/internal/daemon/testdata/rig/stored-background-hold-message.json`, is what `TestTheHoldMessageReaderFindsTheBodyInTheListenersStoredMessage` holds `roleMessageIn` to.
No secret, registration answer or session credential is printed or kept: the front prints a registration as its claim and generation alone.
