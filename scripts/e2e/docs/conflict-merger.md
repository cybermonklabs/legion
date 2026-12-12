# conflict-merger.sh

- `conflict-merger.sh`

  a pull request that conflicts with its base once every step of its task has run is the merger's to resolve (cybermonklabs/legion#4979), on the default steps, whose last step is the acceptance, driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with the push onto the base, the merger's push and its synchronize, CI's settlement and the merge as GitHub envelopes and each role's registration, turns, sign-off and completions over the daemon's own HTTP routes and worker stream:
  in `accepting` the daemon's two reads a minute apart record the conflict and tell the architect once, in an informational message, with no `checks-red` notice and no merge request;
  the sign-off and `retro` ask nothing either, and the move into `merging` starts the merger and asks it on its own role topic to merge the base forward, while the implementer's topic takes no merge-forward message and the architect is told once in a `checks-red` notice naming `merging` and the merger;
  once the merger's merge lands it is told so on its own role topic, with the landed message the daemon composes, and the reviewer is asked nothing;
  a required check that settles red on the new head is told to the merger and the architect, not the implementer;
  GitHub's merge moves the issue to `verifying`, and the read of its checks after the merge closes it, since the project runs no production check and the issue has no check to wait for.
  The daemon recorded `accepting`, `retro`, `merging`, `verifying` and `done` in order.
  The issue never returned to `implementing`, and the daemon did not write `in_progress`.


```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/conflict-merger.sh     # → "conflict merger e2e: PASS in <n>s", exit 0
```

The live proof that a pull request which conflicts with its base once every step of its task has run is the merger's to resolve (cybermonklabs/legion#4979), on the default steps, whose last step is the acceptance.
In `accepting` as the task's last step and in `retro` the daemon records a confirmed conflict and asks nobody;
the move into `merging` asks the merger, and the issue never goes back to the implementer for it.
Runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no agent — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own, as for [`conflict-no-takeover.sh`](./conflict-no-takeover.md#conflict-no-takeoversh).
The proof waits out the minute the daemon waits between a first conflicting read and its second (`internal/workflow`'s `conflictConfirmWait`), which no setting shortens, so a run takes more than a minute.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, the run `conflict-no-takeover.sh` makes too.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or installed |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestAConflictPastTheReviewIsTheMergersLive` (`internal/daemon/conflict_merger_live_test.go`, `-tags e2e`) |
| `proof` | the five steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and that broker, and seeds one root in `accepting` on an open pull request at `head-accepted`, whose base requires `ci`, which passed there, holding its tree's slot, with its architect's claim mid-launch, which the boot relaunches.
The daemon starts every other role itself: the implementer for `retro` and the merger for `merging`.
Facts enter only as production's do:
the push onto the base that asks the daemon to read every open pull request on it, the merger's push and its synchronize, each naming the implement App as its sender, CI's settlement and GitHub's merge as `notifications.github.…` envelopes on the `ENVOY_NOTIFICATIONS` stream;
the daemon's own HTTP routes for each role's registration, readiness and grants, the architect's sign-off and the implementer's completion of `retro`, which rates the plan;
and the daemon's worker stream for each role's turns, which the driver speaks as `legion worker-shim` does (`shimwire` frames).
A goroutine reads `GET /legion/v1/state` ten times a second over the whole run and keeps each phase the issue shows.
Those reads are samples: a phase shorter than a tenth of a second can fall between two of them, as `retro` can here, since the driver completes it at once.
So the order of the moves is read from the daemon's own `workflow: phase changed` lines, which it logs for each move of its transition table once the move commits.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `step1-a-conflict-in-accepting-is-recorded-and-asks-nobody` | the architect's registration and readiness, then a push onto the base, with GitHub answering `head-accepted` `CONFLICTING` | the daemon confirms the conflict on the second read and sends one informational message to the architect's role topic and nothing on its connection, with no `checks-red` notice or merge request and the issue still in `accepting` |
| `step2-sign-off-and-retro-ask-nothing-and-merging-asks-the-merger` | the architect's `POST /legion/v1/signoff` from a turn of its own; the implementer's registration, readiness and retro task; session `ses_merger` named as the holder of the merger's role on the Envoy stand-in while the merger has no claim, the case the first-launch wait of `deliverHeld` guards; GitHub's stand-in set to answer the next read of the base's rules 404; the implementer's completion of `retro` at `head-accepted`, rating the plan; the merger's registration and readiness once it is launched | the issue in `retro`, where the daemon asked no merge forward, the record holds none, the architect took no notice and the implementer's topic took nothing; then the issue in `merging`, `workflow: merge forward asked` naming `merging` and `merge-next`, the read of the merge state the retro's handoff owes, in `merging`, whose read of the rules the stand-in answered 404, the merger launched, exactly one message on the merger's role topic, published only once the merger's launch registered its session, the ask `record.MergeForwardMessage` writes to the merger, printed in full, and one `checks-red` notice on the architect's naming `merging` and the merger; the merger's merging task; over three seconds nothing more on any topic, and no merge-forward message logged to the implementer |
| `step3-the-mergers-push-lands-and-asks-no-review` | the merger's push of `head-merged`, its merge of the base, as `legion-implementer[bot]`, and GitHub's synchronize, GitHub answering it mergeable | the landing on the merger's role topic, the landed message the daemon composes for it, naming both heads; the record's merge forward asked of the merger, landed at `head-merged`; over three seconds nothing on the merger's connection; the issue still in `merging` |
| `step4-a-red-check-in-merging-reaches-the-merger-and-not-the-implementer` | CI's settlement of `head-merged` with `ci` failed, while the implementer's claim is `idle`, so a message to it would be published | the settled checks on the merger's role topic and on the architect's; over three seconds nothing on the implementer's or any other topic, and no role message logged to the implementer; the issue still in `merging` |
| `step5-githubs-merge-moves-the-issue-to-verifying-and-its-checks-close-it-which-never-entered-implementing` | GitHub's merge of the pull request at `head-merged` | the issue `done` once the read of its checks after the merge closes it (the project runs no production check and the issue has no check to wait for); the moves the daemon logged for it (`workflow: phase changed`), exactly `accepting` to `retro`, `retro` to `merging`, `merging` to `verifying` and `verifying` to `done`; every read of the state over the whole run showed `accepting` first and `done` last, each phase in that order, and never `implementing`; the statuses the daemon wrote to Dispatch, none of them `in_progress`; the merge-forward messages the daemon logged, to the merger and none to the implementer or the reviewer |

The proof also reads the two lines the daemon writes for its conflict decisions as its production handler writes them, as JSON (`internal/daemon/decision_lines_live_test.go`), and holds each line to its exact keys: a key the line leaves out or adds fails the step.
Each expected value comes from the seed, the drive, a line the daemon wrote beside it for the same event, or the record read back from the store at that evaluation, and never from the line under test.
Step 1 reads one `workflow: the conflict rule was evaluated`, at `merge-state-read` in `accepting`: its `read` as the read's own line, `workflow: GitHub's merge state of a pull request was read`, names it, `rules` that require `ci` and no current head, the checked head `head-accepted` and its `ci` run as seeded, `green` `["ci"]`, `head-accepted` conflicting with no first read and no merge forward, no reviewer, and `why` `none`.
Step 2 reads one `workflow: the conflict state at a phase entry` at each move, into `retro` and into `merging`, stamped with the time of the move's `workflow: phase changed` line.
Each names the implementer's or the merger's entry the move raised, equal to its phases row, and the conflict as the record holds it at the move, `head-accepted` conflicting with no merge forward.
The record holds the merger's ask once the issue is in `merging`, but the move into `merging` writes its line before its own entry asks, so that line names none.
Step 2 then reads one `workflow: the conflict rule was evaluated` at `phase-entry` in `merging`, with no `read`, `rules`, `green` or `reviewer`, the record's head, base and checks, `head-accepted` conflicting with no merge forward, and `why` `merge-next`, the reason the line `workflow: merge forward asked` names.

Step 2 also drives the one read of the base's rules that the daemon cannot read.
Before the implementer completes `retro`, the driver sets the front of GitHub's stand-in (`rulesRefusal`, in `internal/daemon/conflict_live_test.go`) to answer the next `GET /repos/acme/widgets/rules/branches/main` with 404, GitHub's answer for a branch it does not know, and every other request as the stand-in does.
The stand-in names no ETag, so the daemon's conditional reads of the rules keep no tag, and the read after the refused one gets the ruleset in full.
The retro's completion is a recorded handoff, which owes a read of the pull request: that read finds `head-accepted` still conflicting, now in `merging`, and its read of the rules is the refused one.
In `merging` the rule answers `merge-next` before it reads any rule (`classify.ConflictNeedsMerge`), and the merger's ask stands from the move, so the run asks, tells and moves exactly what it would with the rules read.
Step 2 waits for that read and reads the record after it.
It reads the daemon's one `github: read the base's rules for a conflicting head` line that names an `unread` reason, and the read of the merge state it was made for: the next CONFLICTING read, once every earlier read of the rules has its read logged before it and no other read of the rules comes between.
That read's `workflow: the conflict rule was evaluated`, at `merge-state-read` in `merging`, names `rules` as exactly `{"unread": <reason>}`, the reason the line of that read of the rules names, with no `required` and no `strict`.
It names its `read` as the read's own line names it, the checked head and its `ci` run as seeded, `green` `["ci"]`, `head-accepted` conflicting with no first read, the merger's ask as the record holds it, no reviewer, and `why` `merge-next`.
Every other conflict rule line of the run names `rules` as `{"required":["ci"],"strict":false}`, with no `unread`.

Step 5 reads the conflict state at the moves into `verifying` and `done`, each with no entry and with a tree that does not linger yet, since the root's leave arms its tree's linger after its move to `done`.
At the move into `verifying` it names the merger's merge forward, landed at `head-merged` and not withdrawn, as the record held it before the merge; at the move into `done` it names none, since the merge's entry into `verifying` drops the merge forward after the write that moved the issue.
Over the whole run it reads one conflict rule line for each evaluation, the move into `merging`'s, the confirming read's and each later read's that found `head-accepted` still conflicting, and one phase-entry line for each of the four moves.
Step 1 or step 2 held each of those conflict rule lines to its exact keys, and step 5 fails on any conflict rule line of the run that no step held (`everyRuleLineHeld`), so no line is only counted.
Each line names today's line of phases with no task and no place, since the run has no plan rows.
The conflict state at a move comes from a replay of the merge-state read lines by the daemon's two-read rule, which also names each read that evaluates the rule, and every read of the record from the store is held to agree with that replay.

What the proof stands in for lies outside the change:
the broker is a native `nats-server`, GitHub is a REST stand-in for the pull request (its `mergeable` as the driver sets it, the base branch's ruleset requiring `ci`, behind a front that answers the one read of it step 2 sets 404, and the branch otherwise unprotected, its reviews and the repository a launch reads, with a GraphQL root that knows no pull request), Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), which keeps every status the daemon writes, Envoy's listener is the package's `noticeListener`, which, as the real listener does, names the session a role registered as the holder it stored a message for and refuses a publish to a role no session holds (`refuseUnheldRoles`), the two Apps' tokens are placeholders, and no agent runs:
every claim is launched by the package's fake runtime, which provisions its own workspace so the daemon clones nothing, and each role the proof acts as is driven over the daemon's own worker stream and HTTP routes.
The issue, its pull request, its slot, its architect's claim and its reviewer's released claim are seeded through the store, as every daemon test seeds its fixture.
The configuration, the store and its migrations, the HTTP API, the claim supervision and its worker stream, `openWorkflow`, the JetStream consumers, the merge-state reads, the outbox lanes and the prompt bundle are the real ones.
The driver keeps the daemon's log in memory as the daemon writes it, and reads the daemon's decisions from the lines it logs for them.
The store is read for what no route shows: the pull request's record of the conflict and of the merge forward, and, for the decision lines, the issue's record, its phases rows and its plan rows, of which it holds none.
`CONFLICT_MERGER_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log and the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`.
