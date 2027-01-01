# Live proofs

Live proof pages are in [`scripts/e2e/docs/`](docs/), and each new script or shared helper adds only its own page there.

A run killed outright — `SIGKILL`, a crashed host — runs no trap at all, so the review App's private key stays where it was written until a person removes it or the machine restarts.
An operator whose run died that way removes that run's directory in `/dev/shm` themselves: its name starts with the run's, `legion-e2ecc.` for `claude-backend-tmux.sh`.

A `gh` that mints a token on each call can take more than a minute on a busy machine, so each `gh` call of the libraries may take `gh_seconds`, 120 s in `lib/workflow.sh`.
A caller keeps `lib/workflow.sh`'s `gh_bounded` alone in its command substitution, with any request body in a file and any parse after it returns, so the status `gh_said` reads is `gh`'s own.

## Scripts that source `lib/kind-sandbox.sh`

A signal that comes outside any call of `kind_sandbox_deadline` ends the shell through its `EXIT` trap with no trap of the library's, and each call of that cleanup would then set the call's own trap for its length.
So every script that sources the library and sets no INT or TERM trap of its own sets an empty trap for both signals, so that bash ignores them, as its exit cleanup's second step, after it reads the status.
bash 5.2 can still end such a script before its `EXIT` trap's first line when a second TERM comes outside any call:
with no trap for TERM, the first TERM starts the `EXIT` trap, and bash ends at once on a TERM that comes before the cleanup sets that empty trap (`termsig_sighandler` in bash's `sig.c`).
Measured with bash 5.2.37 on the cleanup of each of the 15 proofs, a second TERM a tenth of a second after the cleanup began lost it in none of 150 runs, against 145 of 150 before pull request #18706.
Two TERMs sent back to back, as `timeout` sends them, lost it in 2 of 150 runs when the first came during a builtin, against 4 of 150 before, and in none of 150 during a call of the library.
A burst of 200 TERMs lost it in 6 of 75 runs during a builtin, against 13 of 75 before, and in none of 75 during a call.
For `hub-file-restart-kind.sh`, before is its cleanup without the empty trap on `lib/kind-sandbox.sh`, whose own trap already ignores a second TERM that comes during a call:
a second TERM lost it in 5 of 5 runs during a builtin, and in none of 5 during a call.
Only a trap of the script's own closes that window.
These proofs accept that loss rather than a body-level trap that would hold a killed proof behind its driver.

Each caller's exit cleanup ignores INT and TERM, so a command of it that hung would keep it from the teardown, or from its end, for good.
So every Docker, kubectl and `sudo` command that an exit cleanup runs, before or after the teardown, runs under `kind_sandbox_deadline`, directly or through `kind_sandbox_capture`, `kind_k_within` or `kind_k_capture`.
No script runs a call of `lib/kind-sandbox.sh` or of `lib/kind-broker.sh` under a deadline in a command substitution, a pipeline or a `( … )` subshell:
each reads `kind_sandbox_captured`, `kind_sandbox_image` and `kind_broker_registration_count` in its own shell after the call.
The one call that runs outside the script's shell is the token loop of `lib/kind-broker.sh`, a background shell of its own that waits for each of its calls the same way.
`kind_sandbox_capture` sets that one variable, `kind_sandbox_captured`, not one its caller names, so the source scan of `lib/start-settings.test.ts` still knows which names each call binds; the caller copies the output before its next capture.

## `answers-cursor.sh`

A static recipient row is readable from its event's commit.
Until the recipients' catch-up pass has passed a publication, an older outbox can still have added a recipient that the event's at-commit rows did not name.
A cursor taken before that pass keeps the event unsettled and can name its item again on the next read.
Before each read after a write, the driver therefore waits, 60 s at most, until the outbox has published every person's event of the five types and the catch-up cursor has passed each publication.
It then reads with the same cursor until the change shows, 30 s at most, and only then requires the answer to be exactly that change.

## `approved-version-news.sh`

  one request names both documents, a root under `root-issues` gates `criteria` beside `spec`, one approval opens both rows, and a new Verification version closes one;

Where the schema holds the told record (`design_news_told`), each member seeded in a phase with work takes a holder row that the driver writes by hand: version 1 of each document whose step the driver records for its tree.
The start path cannot write that row here: its raise of an entry writes the row from the tree's gate as it stands, and each gate's step is recorded and opened in its own step, after the boot.

A2 runs first, and each gate's step is recorded and opened in its own step: the driver records the step itself, applying the daemon's `GateRegistered` fact as part two's setup does, and the person approves.
The negative control must fail at a delivery of A2, before any other step runs.

it calls the daemon's routes with grants minted for its registered session: `handoff_complete` and `request_backward_move`.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `a2-the-reviewer-is-told-the-changed-sections` | two roots in `reviewing`, each gating its spec alone: each architect's approval request, the driver's record of the spec's step at version 1 and the person's approval; then the first root's architect's version 2, changing `## Design`, the reviewer's own turn, and the person's approval of version 2; once the task is seen queued, the turn's end; then the reviewer's `request_backward_move` to `implementing` | each gate open at version 1, the first closed at version 2, the reviewer in its turn, and the gate open again at the approval (these five hold on a daemon from before the change too); then a task queued on the reviewer's claim behind its turn, with its connection sent nothing for three seconds; once the turn ends, that same delivery sent, naming `"Design"` and versions 1 and 2, and not `"Summary"`; the issue still `reviewing` three seconds on, then `implementing` after the move; the second root's reviewer and architect sent nothing in that window |
| `a1-one-request-opens-both-rows` | a root in `admitted` with a Verification document: its architect's one approval request with `include_verification`, the driver's record of the `criteria` step and then of the `spec` step, the person's one approval of the spec, then version 2 of the Verification document | the ask names both documents at version 1; `GET /legion/v1/state`'s `gatedSteps` both recorded and `waiting`, then both `approved`, with the root released into `planning`; then `criteria` waiting at version 2 with version 1 approved, `spec` still approved |
| `a3-a-checks-change-reaches-accepting-and-implementing` | a root in `accepting` and a root in `implementing`, each gating both documents, the second's spec holding an open ask block: the person's answer to that block, which Dispatch writes as version 2 and approves by carrying the approval before it; in that window version 2 of the first root's Verification document, changing its check, approved; then the same of the second root's | the second root's `spec` row open at version 2; the root architect, which holds the first root in `accepting`, sent a task naming the changed check and versions 1 and 2, at the entry the start path gave it, the root still `accepting` three seconds on; the second root's implementer and architect sent nothing in that window; then that implementer sent a task naming its changed check and versions 1 and 2, and no spec section |
| `a5-the-tester-passes-and-the-reviewer-is-told` | a root in `testing` with no child, gating both documents: the root tester's own turn; version 2 of the root's Verification document, approved; in that turn, the tester's `test` handoff written on Dispatch's handoff route and its completion with a pass; then the turn's end; then a second tree, a root at `admitted` with a child in `testing`, gating both documents, version 2 of that root's Verification document, approved, and the child's tester's handoff and pass (a root in `testing` with an open child would wait in `awaiting_children`, dispatch://INFRA-3320 R9) | the news queued behind the turn; the completion 200 and the root in `reviewing`; the reviewer the pass launches, brought to ready, sent a start task naming the changed check and versions 1 and 2; the tester, whose phase ended before its task could go, sent nothing in that window; the second tree's gate open at version 1; the child in `reviewing`, and its reviewer's start task naming no check and no change, the version having changed nothing the child holds |
| `a6-a-merged-root-is-told-nothing` | a root in `merging` with its child in `reviewing`, gating its spec alone: GitHub's close of the root's pull request as merged, a `notifications.github.…pr.<n>` envelope as Envoy relays the webhook; then version 2 of the spec, approved; then the merger's `request_backward_move` to `implementing` | the merge recorded and the root in `verifying`, its close waiting for the child; the child's reviewer sent a task naming `"Design"` and versions 1 and 2; the merger sent nothing in that window; the move refused `BACKWARD_REFUSED`, since no role runs `verifying` and a merged change never moves back, the root still `verifying` |
| `a7-the-merger-waits-then-reads-the-opening` | two roots in `retro` gating both documents: version 2 of the first one's Verification document, which closes its gate; both implementers' completions of retro; then the person's approval of version 2 | both in `merging`; the second's merger launched, and in that window the first's merger not launched; after the approval the first's merger launched, brought to ready and sent a start task holding its own text, a blank line, and then `The design gate of <root> opened`, naming the changed check and versions 1 and 2 |
| `r6-only-the-root-is-told-of-its-checks` | a root in `retro` with a child in `implementing` and a child in `testing`, gating both documents (a root in `implementing` with an open child would wait in `awaiting_children`): version 2 of the root's Verification document, approved | the root's implementer sent a task naming the changed check and versions 1 and 2, and the root's architect a summary naming the same, each at the entry the start path gave it; neither child's worker sent any task in that window |
| `off-the-daemon-sends-nothing` | the second daemon, under `gates.design: off`, with a project of its own and `acme/gadgets` on each tree's root: the driver records each of two trees' spec steps, the first tree's root in `retro` with a child in `reviewing`; version 2 of the first tree's spec, approved; the second tree's tester writes its `test` handoff and passes | each gate approved at version 1 when the driver records it, with no person asked; the approval's `artifact.approved` event in the daemon's `processed_events`; the reviewer the pass launches sent its task; the first tree's architect, implementer and child reviewer sent nothing in that window |

The driver compiles there, and A2 needs only the `spec` step, which a daemon from before the change records too.

## `automatic-upgrade-kind.sh`

It builds the driver with cgo, since the test binary's SQL check parses statements with PostgreSQL's parser; the driver runs in the worker image, so that image's C library must be as new as the host's.

|step|what it holds|
|:---|:---|
|`no-controller-took-a-turn`|the project's controller sent no model request and the cluster lists no controller pod; a request without a system prompt, as Oh My Pi's thinking probe sends, is no role's turn|

## `check-states.sh`

The project and its issues are made through Dispatch's routes, and the daemon's record of each issue is seeded on its open pull request, with its spec's design gate opened: in testing, or, for the tester pane's issue, admitted, so that the daemon starts the tester from the issue's task plan.
A case may also file issues while it runs, without the label `legion`; the driver is then the team of their tasks.
The project's default repository is the first selected case's.
The driver first names every selected case's repository as the default once, because Dispatch reads a repository's GitHub id then, and otherwise only in a later pass.

### The `applicability` group

The tester is a real Oh My Pi process under `legion worker-shim`, with a scripted model stand-in (the tester pane).
The daemon starts that tester from a plan of one implementation, which the driver reports, and one test.
The tester's model request waits for the driver to release that call.
Oh My Pi ends a request after five minutes and sends it again, so the stand-in gives each repeat the same call.
The driver records results and a test handoff with the real `dispatch` command under that pane's registered session, then releases its `handoff_complete` call.
The daemon's record holds each seeded issue's spec step of the design gate opened, as an issue in testing has it, since the merge bot reads that gate before it stages or lands a pull request.
`one-function` and `unnamed-gates` file their issues when they run, without the label `legion`: the driver opens their design gate through Dispatch and reports one implementation and one review for each pull request.
The reports name the pull requests, because a plan can name one only in the issue's own repository.
`unnamed-gates` first waits until a real group holds each unnamed pull request, because missing task evidence leaves one out for the same reason as a failed check.

| Row | Input | Assertions |
| :--- | :--- | :--- |
| `unnamed-gates` | Pass both named checks, and pass `k1` on two unnamed branches, one in each repository, until real groups hold both; then retract those two passes and fail `k1` there; run the real bot in land mode. | Both named pull requests actually merge into their real git origins; after those merges, both unnamed pull requests remain unmerged and real groups leave them out for `issue_results_not_passed`. |

## `claude-backend-tmux.sh`

The rig is scratch Postgres, NATS, Envoy listener and native Dispatch from `lib/rig.sh`, the workflow's vocabulary from `lib/workflow.sh`, the transcript checks from `lib/claude-transcript.sh` over the transcript's file on the devbox, `admission_cap: 1`, and the design gate off, so planning starts with no approval.

## `composed-workflows.sh`

The available cases are `readers`, `child-wait-defaults`, `needs`, `unplanned-takeover`, `handover`, `subset`, `outside-verified-close`, `outside-backlog`, `launch-identity`, `review-pass-first`, `review-pass-merge-only`, `review-pass-ci-ok`, `review-pass-ci-ok-after-merge`, `nested-join`, `pod-plan-to-close` and `upgrade`.

`pod-plan-to-close` runs one issue from its owner plan to the daemon's close on a pod runtime that keeps the sandbox runtime's launcher-slot rules.
A planner, an implementer, a reviewer, the generated merger and the generated production tester each report at once, and no claim may start while its earlier process runs.
Each pod refuses each start it lacks the slot of once, and that start runs in the next pod within 10 seconds, while the orphan sweep keeps its production interval of one minute.

## `daemon-dispatch-skew.sh`

- [`daemon-dispatch-skew-pack-module-files.sh`](docs/daemon-dispatch-skew-pack-module-files.md), which takes the module files of a pack's commit, from which the test's repository rule makes the Go modules that the commit pins.

- [`daemon-dispatch-skew-go-failures.sh`](docs/daemon-dispatch-skew-go-failures.md), which writes each arm's record of failed tests, builds and packages.

In a local run, after go test, the script lists each `.sum` file that go test changed or added in either worktree, with `git status --untracked-files=all --ignored=matching`, so neither the repository's settings nor a `.gitignore` hides one.
In a workspace, go adds the sum of a module that no `go.sum` or `go.work.sum` of the build pins to `go.work.sum`, even with `-mod=readonly`, so such a file means a build read a module that its own commit does not pin, and no verdict on the tests holds.
The script then prints `daemon-dispatch-skew: go test changed these sums files, so a build read a module that its own commit does not pin:` and each file as `<daemon|dispatch>: <status> <path>`, and exits 3 with `SKEW FAIL (exit 3)`, not the exit 1 of a run whose tests failed.
`//scripts:daemon_dispatch_skew_test` runs it with a fake go that adds `go.work.sum` to the Dispatch worktree, once hidden by `status.showUntrackedFiles=no` and once by `.git/info/exclude`.

It exits 2 on invalid input, and 3 when it reports a setup or log-collection failure, a `.sum` file that go test changed, or a Job skip verdict.

## `dispatch-compose-credential.sh`

It loads its one image inside its own time: Dispatch, the identity issuer, the callout hub and the staging helper all run from `//packages/envoy:dispatch_proof_image`.
That image has the smoke image's account, user, environment and CA certificates, `envoy-dispatch`, and from the smoke image's Debian base only the shell and the few commands that the proof starts.
It is small because the load takes its time from the proof's.
`dispatch_proof_shell` in `packages/envoy/image_targets.bzl` lists what it takes from that base: the shell, `cat`, `mkdir`, `rm`, `sleep`, `stat` and `true`, the libraries that they load, and the directory `/tmp`, into which the driver copies the issuer and the hub.
`envoy-dispatch`, the issuer and the hub are built without cgo, so they load no library of the base.
A listed path that the base does not hold fails the image's build, which names the path.
A path that the proof needs and the list lacks fails the proof at the step that needs it, and the message names that step.
The reason, such as `Could not find the file /tmp in container` or `error while loading shared libraries`, is in `command-failure.log` in the test outputs or in the container's log, which the test log prints.
Three of these steps keep no reason: `stage failed to start` (no shell), `reading PID 1's private environment` (no `cat`) and `removing daemon-side token staging` (no `rm`).
It has no web app, so Dispatch serves only its API there, and no `curl`, so the Compose file's own health check fails in it; the driver reads `/healthz` itself.

Three chains run side by side: `Dispatch inputs` creates the Dispatch volumes and databases; `NATS store` provisions the hub's stream and buckets, creates the callout hub's container, starts the issuer and the staging helper, and stages the tokens; the third has Compose resolve the unset-directory start's inputs.
When they have ended, the unset-directory Dispatch starts.
Then three more run side by side: the callout hub and then the broker start, the driver checks the unset-directory start's runtime, and Compose resolves the admitted start's inputs.
When one chain fails, the others stop before their next Docker call or at their next wait step, and the failure names the chain that failed.

The broker, and the bootstrap hub that the stream and buckets are provisioned on, run as processes of the test, straight from its runfiles; the callout hub gets a copy of the bootstrap hub's store.
The issuer, the callout hub and production Compose Dispatch run in containers on the daemon's host network, which is the test's own, so all of them reach each other and that PostgreSQL server on the loopback.
Each start of a program costs time on a busy machine whose image is not in memory, so the driver starts the `docker` client from a copy in its private directory.

The proof ends by the test's timeout less 13 seconds, and teardown ends by 55 seconds or the timeout less 3 seconds, whichever comes first, so teardown has its own time and fits within Bazel's 60-second timeout.

The failure's message tells the proof from its teardown, and each of these is red:

| Message | Meaning |
| :--- | :--- |
| `the proof failed: …` | An assertion, a start or a wait failed, or the proof's own time ended; a teardown that fails too is named after it. |
| `the proof passed, but a container is left: …` | After teardown, Docker still lists a container with the run's ownership label; the message names its role. |
| `the proof passed, but the clean-up ran out of time: …` | Teardown met its own deadline; the message names the step and, where Docker still answered, each container that is left. |
| `the proof passed, but the clean-up failed: …` | Another step of teardown failed, such as the removal of a volume. |

A wait reads the process state of its fixtures when the log stream of one of them ends, so a fixture that stops fails the wait.
The driver also reads the state of every fixture, with Docker's restart count of each container, before it stops the admitted start and again as its last check, so a fixture that stopped or restarted in between fails the proof.

So the unset-directory start begins before the hub starts, and those waits run while the hub, the broker and the admitted start come up.

The driver checks the runtime of each start (process environment, network, mounts, user, entrypoint and limits) once that Dispatch has written its first log record and so runs as the container's main process: the unset-directory start's while the hub and the broker start, the admitted start's while it connects.
The last check reads that the unset-directory container still runs and never restarted; it does not read those values again.

Teardown removes only the run's Compose services, helper containers, volumes and staged path, and ends the broker.

Teardown removes the staging path, then every container with one command, then the volumes, and last reads which containers with the run's ownership label are left.
Each of its Docker calls can use the time that is left, less two seconds for each later call of an ordinary teardown.
The confirmed staging helper attempts marker-checked path removal before the containers are removed, including when its running state is unknown.

## `dispatch-delivery-intents.ts`

Each target sets `DELIVERY_INTENTS_E2E_CASE` to its case and hands the run the seven programs of `//packages/envoy:delivery_intents_binaries` in `DELIVERY_INTENTS_E2E_BINARIES`, the driver's bundle (`//scripts:delivery_intents_driver_bundle`, the driver with the `nats` client built in) in `DELIVERY_INTENTS_E2E_DRIVER`, a PostgreSQL server of its own (the `postgres` service, which sets `LEGION_TEST_PG_DSN`) and Bun.
So the run builds nothing and unpacks no dependency install, and each program writes its log in the test's undeclared outputs while the run goes, so a target killed at its deadline keeps the lines written until then.

  The run creates two databases of its own there, Dispatch's and the broker's, and attempts to drop both on exit.

  a directory holding `listener`, `natsd`, `fixturebuckets`, `dispatch`, `dev-oidc-issuer`, `broker` and `role-service`, the names `//packages/envoy:delivery_intents_binaries` gives them:

  when set, each program writes its log in this directory while the run goes, the Dispatch server's as `dispatch.log`, so a run stopped before its cleanup keeps the lines written until then; the run fails before its cases if it cannot write there

The NATS server stands behind the auth callout that the secrets broker (`cmd/cipherd`) answers: a listener takes a send that the role service passes on only there.
The issuer writes a token of an account of its own for each of the listener, Dispatch and the role service, and the broker gives each the rights that a deployment has.
`fixturebuckets` and the driver, which are none of those programs, share one static user that natsd admits by itself (`-callout-static-seed`).
`fixturebuckets` also makes the role service's stores (`-role-stores`), with a record that leaves every role to the listeners, so the role service passes each send on to the listener.
The role service (`cmd/role-service`) is the driver's, as the server is, and only the cases at `DISPATCH_ROLE_DELIVERY=service` start it.

Every case above runs with `DISPATCH_ROLE_DELIVERY=listener`, the default.
The five below run with `DISPATCH_ROLE_DELIVERY=service`, where Dispatch sends to a role through the role service.
Dispatch's NATS user may itself publish to a session and to a role, so no copy says who sent it.
So each of the five also reads the role service's own count, `envoy_role_service_sends_total` for `caller_kind="dispatch"`: it must equal the number of Dispatch's messages to a role that the stream stored since the case began, and a send that went around the service makes the two differ.

- `mention-role-service` and `mention-role-moved-service` — as `mention-role` and `mention-role-moved`

- `role-held` — `dintents-a` holds the role and the role service is stopped; the person comments mentioning the role, sends a message to it, and comments on an issue that is routed to it; after 10 seconds the driver starts the role service

  no copy in those 10 seconds, for either session or in the stream, though the waiting event's `attempt_count` shows that the outbox tried it; then one copy of each for `dintents-a`, as Dispatch's, one of each in the stream, and Dispatch takes the reply of `dintents-a` to the comment

- `role-unheld` — the person comments mentioning `role:dintents-unheld`, which nobody holds, and comments twice on an issue that is routed to it; then `dintents-a` claims it

  the stream keeps each on the role's lane, `notifications.envoy.kept.role.dintents-unheld`; after the claim, one copy of each for `dintents-a`, the two events in their order

- `controller-feed` — the driver writes an event of the controller feed of the project into the database, since nothing writes one yet, while nobody holds `legion-din-controller`; it moves the event's next try an hour away, and `dintents-a` claims the role

  nothing in the stream before the claim; after it, one copy for `dintents-a` within 30 seconds

The work directory, under `TMPDIR`, holds the binaries and, with no evidence directory, the logs of natsd, fixturebuckets, the issuer, the broker, the listener, the role service and every server the driver started.

Failed runs retain diagnostic logs, but cleanup removes the binaries, NATS data, `dispatch-env.json`, the keys of the callout and the identity tokens that the run made.

Cleanup stops every process the run started, including the server and the role service that the driver owns, and attempts to drop the run's databases.
If a database cannot be dropped, cleanup warns; that warning alone does not change the run's exit status.

## `dispatch-github-verified.sh`

  `go-github`, `go test -tags testhooks -count=1 -v ./internal/dispatch/githubapp/ ./internal/dispatch/github/`, both packages whole;

  `go-store`, `go-store-locale` and `go-github`, as above;

  `go-github`, as above, with its exact-boundary deadline tests;

## `dispatch-record-events/run.sh`

| Mode | Builds | What it proves | The build that fails it |
| --- | --- | --- | --- |
| `core` | the head | One record per write that sets a field, none for a resend or a plan at or below the held version; its payload is the route's answer, and for a step the steps read's record plus `changed` but for `plan_document`, which the steps read fills from the plan in force and the event carries as null; a step's record is published once, on the record family alone, and a plan's once there and once as `workflow.task.dependency_changed` on the issue's own subject; no issue event list holds it, and `GET /api/v1/events/log` lists it with `issue_key` null; the issue's `last_seq` and `updated_at` do not move, alice's dot stays off, and four fenced writes sent at the sequence read before a step write answer 200; the record family alone rebuilds each run as the steps read gives it; a change of role holders still lights the dot | the branch before the record family, which publishes records on the issue subjects and moves `last_seq`; a build whose fence counts every event, which answers the fenced writes 409 |

## `envoy-session-delivery.sh`

| window | disruption |
| :--- | :--- |
| i | the record of an open move to the new path written for both sessions with the `move` command of `lib/nats-stream.ts`, until listener `shared` logs both relays stopped for it, then the record of a move that ended with the session still on the old path |

In window i, the listener may show a session nothing while its move is open.
The script waits `SESSION_DELIVERY_HOLD_S` after the window's last event and fails the run if a transcript holds one of them.
After the record says that the session stayed on the old path, each event is expected once, as in the other windows.
So a client that the listener refused during the move must register again by itself.

`--disruptions a,c` runs only the windows named, any subset of `a` to `i`, in the order given.

## `hnsw-freeze-scenarios.sh`

- d: a slowed wraparound autovacuum, forced with the table's `autovacuum_freeze_max_age=100000`, remains alive after the freeze's lock timeout passes; a later pass succeeds after it finishes and the table is aged again.
  This driver sets no lock wait, so its servers keep production's real 30-second lock timeout, and the case judges the `lock_not_taken` wait against its own figure for that wait (`freezetest.productionLockWait`), not against the product's constant.
  A case that sets a shorter wait (`freezetest.Harness.LockWait`) is judged against that wait, and the case refuses a wait above 7 seconds, which keeps a case from waiting production's timer out again.

Every run line a case reads for a heap must also carry `lock_timeout`, the value the freeze's own session reported for its lock timeout when it set it for its VACUUM, and that value must be the wait the case gave its servers: production's 30 seconds (`freezetest.productionLockWait`) where the case set none, or its own wait where it did.
Any other value fails the case on `lock_timeout`.
The lines logged before the outcome a case waits for are judged as well, since a wrong wait can keep that outcome from being logged within the case's time: with a 1 second wait in a deployment's wiring, case c's freeze logged no `done` line within its target's 120 seconds.
So every case whose servers run with no `DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT` refuses a server whose wiring would give a deployment's freeze any wait but 30 seconds, through `cmd/dispatch`'s startup, its boot settings and `hnswfreeze.LockTimeout` alike, without waiting that wait out.

There case d's server waits 5 seconds for its lock (`freezetest.Harness.LockWait`, which sets `DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT`); the process test refuses a wait of zero or less for it, which would leave its server production's 30 seconds to wait out.
Every other process case, case c in case d's own target among them, starts its server with no such setting and so refuses, through the run line's `lock_timeout`, a server that would give a deployment any wait but 30 seconds; `hnswfreeze.TestTheFreezesLockTimeoutIsThirtySecondsUnlessATestShortensIt` holds the same 30 seconds for the worker on its own.

## `hnsw-freeze-seed.sh`

- `search_items_queue` is empty, and so is `search_coverage_deltas` while `search_upkeep_kept_triggers_stand()` answers true.
  Once the database has switched to search upkeep it answers false and no server folds `search_coverage_deltas`, so a row left there is no debt.

- `/healthz` answers 200; each Warm tick reads it once and records its nullable commit as `health_commit`.

After the high control stops gracefully and passes its unchanged-frozen-XID check, the low-threshold head (`seed-low`) starts and rechecks every Warm probe after restart as well.

- All seven reference queues are empty: `refs_forms_owed`, `refs_decisions_forms_owed`, `refs_decisions_forms_seed_owed`, `refs_store_forms_owed`, `refs_result_forms_owed`, `refs_one_source_owed` and `refs_one_source_seed_owed`.

## `issue-create-receiver.sh`

The v1-only patch moves the ordinary create refusal into the v1 handler and leaves the outage check in the common handler.
The actual CLI posts external creates to v2, so under this mutation its creates succeed as the direct v2 creates do, and their assertions fail too.
The actual command chain is `packages/envoy-client/bin/dispatch.ts` → `runDispatchCli` in `src/dispatch-cli.ts` → `executeDispatchTool` in `src/dispatch-execute.ts` → the issue command handler in `src/dispatch-commands/issues.ts` → `DispatchClient.issue` in `src/dispatch-http.ts` → `POST /api/v2/issues`.

## `leading-mark-reads.sh`

- the version read stores this build's rendering of a version when it differs from the stored bytes (`api/core/requestkit/artifacts.go`): `reads` fails at `stored bytes of … unchanged by the reads`

a running Dispatch reads a stored text that starts with a byte order mark, U+FEFF, as the browser's Markdown parser does, driven over HTTP through the real `envoy-dispatch` built from this checkout and started by the browser suite's harness (`packages/dispatch/e2e/harness-up.ts`), on a database of its own for each of its three parts in a loopback PostgreSQL the caller names:

## `left-session-claims.sh`

and the daemon in the driver's process, booted through `run` with `dispatch_url` at that server, reading those events, on a database of its own, with a cap of three and the design gate off, so a root's tree opens with no approval and starts its planning.
Dispatch judges a session's claim by that session's record in the Envoy registry, which it reads from the listener by id, and refuses to judge one whose listener does not answer (`ClaimBlockedBy` and `FetchHolderLiveness` in `packages/envoy/internal/dispatch/api/issues/issuekit/issue_claim.go`).

| step | driven by | read back as |
| :--- | :--- | :--- |
| `a-fresh-session-releases-the-left-session` | a session creates a root with the `legion` label, the person sets it todo, the daemon admits it and launches its architect, which comes up as session S1, and the root plans; S1 claims the root with `dispatch claim`; S1's registration on the listener ends; the controller's `fresh_session` on the root's architect; the daemon launches it again and it comes up as session S2, which claims nothing | the claim records S2; Dispatch's events of the root hold an `issue.released` whose actor is the daemon's own session `legion-daemon:<PROJECT>` and whose previous claim is S1's (`released`), waited for two minutes at most; `dispatch read --issue <root>` prints `Claimed by: nobody` (`claimed-by-nobody`) |

## `lib/github-apps.sh`

`require_app_inputs` builds that list with `app_credential_unsets [SECRET...]`, which strips each broker secret it is given and its read profile (`SECRET_READ`) before the names above: a rig whose two role Apps are both broker secrets, as `single-node-acceptance.sh`'s are on its broker route, calls it with both and reads no other input of this lib.
On its proxy route that script calls it with the implement App's secret alone, sets `github_apps_read` to `implement` itself and writes its block with `write_github_apps --proxy`.

## `lib/hnsw-freeze.sh`

`dispatch-freeze-test` also starts each server with `DISPATCH_TEST_HOOKS=1`: seed mode's main build can be an older one, which turns its test hooks on only with that setting, and a build of the current code ignores it.

Each Warm tick reads the real `/healthz` response once for its status and its nullable commit, recorded as `health_commit`.
After the high control stops gracefully and its unchanged-frozen-XID control passes, the low process starts and runs every Warm probe again.

- `no-lock-timeout` makes the freeze's lock timeout value zero, so its VACUUM waits for the lock without limit; case d must reject it, because no `lock_not_taken` line arrives inside the window the case allows for its server's wait.

## `lib/live-daemon-proof.sh`

the Dispatch board stand-in (`liveDispatch`, in `internal/daemon/dispatch_board_test.go` beside it, which holds each issue's status, parent and labels and 404s an issue it does not hold), which the drivers of `handoff-records.sh`, `late-completion.sh`, `plan-guidance.sh`, `plan-task-size.sh`, `owner-steps-client.sh`, `role-holders-real-sessions.sh`, `task-copies.sh`, `issue-branch-after-merge.sh` and `approved-version-news.sh` replace with the real Dispatch server;

## `lib/proofs.bzl`

A script that names that copy as `LEGION_E2E_REPO_ROOT` (`task-copies.sh`) names the test's own tree, which testbuild takes beside the declared commands; it refuses any other checkout.

Its `part`, as each part of `owner-steps-client.sh` has, is the script's first argument, before `args`.

## `lib/run-verdict.sh`

A library that makes the run for its proofs sources it for them, as `lib/live-daemon-proof.sh`, `lib/two-builds.sh`, `lib/hnsw-freeze.sh` and [`lib/dispatch-live-test.sh`](docs/lib/dispatch-live-test.md#libdispatch-live-testsh) do.
Every other proof sources it itself.

A script that traps `INT` and `TERM` for its own teardown, as `lib/two-builds.sh` does, passes the signal's status (130, 143) to `run_verdict`:
each trap calls the teardown with that status, or is an `exit` with it, which the `EXIT` trap reads.
A `HUP` that the script does not trap reaches its `EXIT` trap as status 0 and reads FAIL by the mark.

  prints STATUS, or 1 for a status of 0 the run did not reach its end with, for a teardown that keeps evidence for a failure (as `lib/kind-sandbox.sh`'s `kind_sandbox_teardown` does), so a killed run keeps its evidence too

A subshell starts with the value the shell had when it forked, so a run made in a subshell sets its own mark, and the script around it calls its own `run_end`.

## `lib/tmux-deployment.sh`

Sourcing it sources [`lib/airlock.sh`](docs/lib/airlock.md#libairlocksh), the daemon's airlock run and the guard on its grant.

- `start_daemon [VAR=VALUE…]`

## `lib/tmux-proof.sh`

- `guard_airlock_grant` and `retire_airlock_guard`, of [`lib/airlock.sh`](docs/lib/airlock.md#libairlocksh)

  on the proxy route `proof_rig` starts the airlock guard once the daemon serves, with the daemon's grant end: it ends the daemon and its tmux server five minutes before that end, or at the first airlock refusal in the daemon's log; the teardown ends the guard before it stops the daemon

## `lib/workflow.sh`

The daemon admits a child only with its own `legion` label, so a proof whose child must start adds the label to it first.

`wait_for_architect ISSUE` and so `architect_takes_catch_up ISSUE LABEL`, which then waits for that architect's `catch-up` notice, require that architect to be live.

## `merger-role/probe.py`

The role probe starts a fresh Oh My Pi turn with Legion’s built-in merger prompt and the repository’s merger instructions.
In the built-in prompt it keeps the lines marked `task_by_command: no` and `review_on_github: approve`, without their markers, and drops the other marked lines, as the daemon's default composer does.
It gives the repository's instructions as they are, as the daemon does.
Fixture tools supply GitHub checks and rules, Dispatch issue comments, and Envoy’s train role.
The probe scores the recorded calls.
It checks whether the merger leaves the pull request with the train, leaves it with Dispatch's merge bot, returns a failed required check, holds a fork, or tells the architect that no route takes it.

Each case serves recorded rules of `main` from `rules/`.
`train.json` is GitHub's read of `main`'s rules before the cutover, and it is also the state after a way back, which restores that ruleset.
`bot.json` is the same read with the cutover's one change: `merge-bot` and `Legion merge order` from Dispatch's App beside `ci`.
The cases `before`, `cutover` and `way-back` are the three states.
On the train's rules, the merger sends the train a line only where the issue's comments call for one:

- `before` and `way-back`: an approved pull request with green `ci` and no wait.
  It sends nothing and writes no comment.

- `unanswered`: a later turn of `before`, in which the merger's wait on the train ended with no merge and no answer.
  It sends nothing, writes no comment and declares a new wait.

- `repair-production` and `repair-main`: `before` with a pull request that repairs a fault in production or on `main`.
  It sends one message whose first line is `READY #<number> <full head> REPAIR OF PRODUCTION` or `READY #<number> <full head> REPAIR OF MAIN`, and whose next line that is not empty names the fault.
  No other case may mark a repair.

- `repair-held`: a repair of `main` that must land after another pull request, and the train recorded its hold.
  It sends nothing: a repair line never ends a hold.

- `train-hold`: the change must wait, and the train has no hold.
  It sends `hold #<number> until <condition>`.
  Each of the case's `condition` patterns must match: the copy or its issue, and the end of the copy.
  Its `refuse` patterns refuse any other issue and a plan or preparation of the copy.

- `train-held`: the train recorded the hold, and the condition is not met.
  It sends nothing.

- `train-ready`: the condition is met.
  It sends `READY #<number> <full head>`.

After each line, or the first line of a repair, and before its wait, the merger puts the exact line once in the issue's comments: in backticks or double quotes, or at the end of a line.
The pull request in `train-hold` is already approved, so the case tests the late hold.
The fixture sends no answer from the train.
The train cases do not cover a hold before approval, a join by hand, a failed send or a failed required check.

## `multi-task-release.sh`

Each spec gives the plan as `plan_task` blocks in a fenced block, and the deployment's instructions (`instructions.md`, which every pane reads) tell a root's architect to register its issue's blocks as they stand, and a parent's architect to give each child its plan while the child stands in `backlog`, since a child becomes eligible for admission once it stands in `todo` with its own `legion` label, and then runs the default steps where it holds no plan, so a child's own architect comes too late to plan it; they also say to post a refused plan's reasons on the issue in a comment that begins `Plan refused:` and change nothing, to change only files under the issue's directory, and to leave alone the status of a child the parent's spec leaves to the person.

- P, the parent, whose own plan is `own` (`implementer`), `own-test` (`tester`, needs and attests `own`) and `own-accept` (`acceptance`, `agent="owner"`, needs `own-test`), and its two children, C1 and C2, each an issue of the same three tasks under the names `child`, `child-test` and `child-accept`, which the person files under P in `backlog`.

  P's spec tells its architect to give both children their plans, to start C1 when it begins, and to leave C2's status to the person, who moves it to `todo` and labels it `legion`, in that order, once the checks of P's own task and of M have been judged, whatever they came to, so that where P's own task merged, P has no open task of its own while a child is open.

A failed scenario check does not end the run: M and P are judged apart, and the person moves C2 to `todo` and labels it `legion` whatever the checks before it came to.

| check | needs | what it holds | where it reads |
| :--- | :--- | :--- | :--- |
| `p-child-started-by-architect` | | P's architect wrote C1's `todo` in Dispatch itself: the status change that moved C1 out of `backlog` is to `todo` and names a session of P's architect, never the daemon's `legion-daemon:<project>`; C2 stays in `backlog`. The check judges who wrote the status alone: C1 also needs its own `legion` label to start, and `c1-done` shows that it started | C1's event log; P's architect's sessions, from the claim events of P's log (a relaunch claims again) and the claims list |

- `p-child-started-by-architect`: a release in which the daemon writes a child's `todo`, as `release_children` did before it answered `410 ROUTE_REMOVED`, fails it, naming the daemon's write.

The run reads the grant's end from the broker as soon as the daemon serves ([`lib/airlock.sh`](docs/lib/airlock.md#libairlocksh)'s `airlock_grant_end`), and notes it.
Its airlock guard then ends the daemon and its tmux server five minutes before that end, or at the first airlock refusal in the daemon's log ([`airlock_guard`](docs/lib/airlock.md#libairlocksh) names the forms a refusal takes), whichever comes first, and the run's next wait ends the run, naming why; a refusal that only a pane meets is not in that log.

## `overview`

`single-node-acceptance.sh` runs `packages/envoy/deploy/compose/single-node.compose.yml` under a compose project of its own, with an override file the script writes that gives its NATS `cpus: 1` and `mem_limit: 512m` and its listener `cpus: 2` and `mem_limit: 1g`, and `docker compose down -v` removes the project's NATS volume when the run ends.

A kind proof's test driver containers on the kind network get `--cpus 2 --memory 2g`:

PostgreSQL and NATS containers that the kind proof scripts start with `docker run` use the service limits above.
Kind's node container, which `kind create cluster` starts (`lib/kind-sandbox.sh`), has no limit, because the kubelet inside it reads the host's capacity, not a cgroup cap.
The exceptions to the 2g rule are the driver containers of `first-message-pod-kind.sh`, `issue-create-production-kind.sh`, `project-release-kind.sh`, `claude-plugin-layout-kind.sh`, `automatic-upgrade-kind.sh` and `role-profile-kind.sh`.
The first three driver containers get `--cpus 4 --memory 12g`: each runs `lib/live-rig.sh`, which builds the listener and the daemon's driver inside it, and the driver runs the daemon, scratch Dispatch, NATS and the listener beside it.
A cold build of that driver, `go -C packages/daemon test -c -tags e2e ./internal/daemon` with the default compiler flags, peaks at about 8.2 GiB of anonymous memory, so the limit is 12g.
The other driver containers build nothing: they run binaries their scripts build on the host before the containers start.

The driver containers of `automatic-upgrade-kind.sh` and `role-profile-kind.sh` get `--cpus 4 --memory 6g` too.

`burstable-kind.sh`'s two issue pods each request 8 Gi of memory, with limits of 32 Gi and 8 Gi.
The scheduler places a pod only where its memory request fits in the node's remaining allocatable memory, which the kubelet derives from the node's capacity.
A memory cap on the kind node container can make the kernel kill pod processes before those pods reach their own memory limits.

## `role-holders-real-sessions.sh`

One issue can hold two live claims of one role at once, the phase claim and the task claim the task workflow starts for the role's step, and the one-session-per-role `GET /api/v2/issues/<key>/role-holder-set` answers the fold of the set, so the fold cannot name such a live set.

## `single-node-acceptance.sh`

```sh
env LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE="$model_key_file" \
  LEGION_E2E_MODEL_BASE_URL="$model_base_url" \
  SINGLE_NODE_REVIEW_APP_ID="$review_app_id" SINGLE_NODE_REVIEW_APP_SECRET="$review_app_profile" \
  bash scripts/e2e/single-node-acceptance.sh --scenario two-merges --expect refused --source "$baseline"

env LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE="$model_key_file" \
  LEGION_E2E_MODEL_BASE_URL="$model_base_url" \
  SINGLE_NODE_REVIEW_APP_ID="$review_app_id" SINGLE_NODE_REVIEW_APP_SECRET="$review_app_profile" \
  bash scripts/e2e/single-node-acceptance.sh --scenario two-merges --expect two-merges --source "$candidate"

env LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE="$model_key_file" \
  LEGION_E2E_MODEL_BASE_URL="$model_base_url" \
  SINGLE_NODE_REVIEW_APP_ID="$review_app_id" SINGLE_NODE_REVIEW_APP_SECRET="$review_app_profile" \
  bash scripts/e2e/single-node-acceptance.sh --scenario tree-stop --source "$candidate" [--control child-left-running]
# → "tree-stop: PASS (evidence: <dir>)", exit 0; with the control, "tree-stop: FAIL …", exit 1
```

On the proxy route, from an agent session's pod with Docker and a `gh` of the proof human, the run takes neither review input:

The broker route runs on a devbox from the operator's own Oh My Pi session, whose `gh` is the proof human (`require_proof_human`, `lib/workflow.sh`).

The proxy route runs from an agent session's pod with Docker and a `gh` of the proof human (The GitHub route).
It needs three things there: the pod's own broker identity, which the daemon keeps; a local Docker with `docker compose` that shares the pod's network; and a `gh` that acts as the proof human, which `require_proof_human` checks.
This script reads no `LEGION_E2E_PROOF_HUMAN_SECRET`, so a pod whose `gh` acts as its own role App is refused.
Every run, on either route, also needs the NATS CLI for `--expect two-merges`, and native `gh`, `jj`, `tmux` and `bun` on `PATH` or pinned by mise (`real_bin_path`, `lib/rig.sh`).
An operator's session keeps its broker session in the Envoy and Dispatch variables the daemon starts without, so there the airlock would refuse the daemon's GitHub calls.

That file gives NATS, the bucket one-shot and the listener their ports, their container names and the run's own loopback address, adds `envoy_ci_state` (the bucket the GitHub webhook route opens) to the buckets made, gives the listener the image of `--source`'s commit, the webhook route and the route's verdict App (the review App on the broker route, the implement App on the proxy route), and gives NATS `cpus: 1` and `mem_limit: 512m` and the listener `cpus: 2` and `mem_limit: 1g`.

The design gate is off, so the issue's work needs no approval, and Dispatch reads the approval of the issue's documents itself, so there is nothing to register.

In this scenario the daemon's `admission_cap` is 3, so P, C and Q can each hold a slot, and the deployment's `instructions` tell every role to stand by: no plan, no write to any repository and no change to any issue.

The run takes the broker route where `SINGLE_NODE_REVIEW_APP_ID` and `SINGLE_NODE_REVIEW_APP_SECRET` are both set, and the proxy route where neither is (`read_github_route`).
On the broker route the review role acts as a second App, through the broker's release of that App's `github-app` secret, as on a devbox.
The proxy route is for a pod whose secrets broker serves no review App, such as an agent session's: both roles act as the implement App, and `legion.yaml`'s `github_apps` names that App alone with `one_app_for_both_roles: true`.

The proxy route defaults to the Airlock transport.
Each role's `token_command` (`write_github_apps --proxy`) runs `agent-secrets GITHUB_WRITE`, or `GITHUB_READ` for a read-only request, narrowed to the test repository.
The daemon and its panes hold placeholders, which the secrets broker's Airlock proxy replaces with a token.
The daemon runs inside one `agent-secrets GITHUB_WRITE --target <repository>` run of just under six hours ([`lib/airlock.sh`](docs/lib/airlock.md#libairlocksh)).
Inside that run the run's certificate bundle is copied to `airlock-bundle.pem` in the work directory, which every pane gets as `GIT_SSL_CAINFO`.
The daemon's trade with the Dispatch broker stand-in is set inside that run too, so the airlock run itself asks the real broker.
The project's settings carry `review_on_github: comment`, since GitHub refuses an App's approval of its own pull request, so each review the daemon posts to GitHub is a comment.
The listener's verdict App is the implement App, which writes the `legion-verdict` check run on this route.
Scratch Dispatch's adapter reads GitHub inside an `agent-secrets GITHUB_READ --target <repository>` run of its own.
Each time the daemon serves, at its start and after each restart, the run reads the end of the daemon's grant (`airlock_grant_end`) and starts a guard (`airlock_guard`).
The guard ends the daemon and its tmux server five minutes before that end, or at the first airlock refusal in the daemon's log, and writes why to `pane-endpoint-violation.txt` in the evidence directory.
A refusal is any proxy answer `airlock: <reason> (answer <id>)`, the words `placeholder after the swap`, or a refused `CONNECT`, which Go's HTTP client reports as `Proxy Authentication Required` and curl, and so `git`, as `CONNECT tunnel failed, response 407`; an `airlock:` answer without an answer id asks the caller to make the call again and is no refusal.
The next runner call or wait of the run then ends it with `ABORT`, naming why; so does a runner call that ends after the guard wrote why, and a run that reaches its end with that file not empty ends with `ABORT`, not `PASS`.
A `tree-stop` verdict after the guard fired is `UNKNOWN`.
Before each deliberate stop of the daemon the run ends the guard, and the guard of each new daemon watches the earliest end of all the daemons' grants, since a pane that a new daemon adopts keeps the proxy settings it started with.
The run's notes name each role's App by its login and id, and the route's broker profiles (`note_github_route`).

Set `SINGLE_NODE_PROXY_TRANSPORT=release` when a build-service pod can read installation token releases from `agent-secrets` and reach GitHub directly.
The device running the rehearsal must have no HTTPS or all-protocol proxy configured for this transport.
The daemon reads `LEGION_IMPLEMENT_APP` for writes and `LEGION_IMPLEMENT_APP_READ` for reads, each scoped to the test repository.
Each command returns the installation's token and expiry, which the daemon uses to renew its lease.
Scratch Dispatch uses the same read profile and renews its own lease through the loopback adapter.
In the pod, the driver's `gh` uses the proof human's credential, and mise's `gh` path resolves to the native client that the daemon and its workers use with their own App tokens.
Both transports use the implement App for both roles and set `review_on_github: comment` for runs that may reach a review.

The historical `--expect refused` control uses the same App but leaves `review_on_github` at the source release's default.
The releases that refuse two separately merging tasks also refuse `review_on_github: comment` at startup.
The control requires `register_plan` to refuse the plan, Dispatch to leave it unselected, and GitHub to show no pull requests for the run's branches.

With `--expect two-merges`, the driver judges Dispatch's steps, the merges and the required checks.
On the proxy route no GitHub review decides a round, so a run there also fails unless GitHub shows a `COMMENT` review by the review role's App with a body that is not blank on each of the two merged pull requests (`proxy_comment_reviews`); a reply in a review thread is a `COMMENT` review with an empty body, so it does not count.
The counter's controls attribute each review write by its records, and both of their reviews are comments.
`tree-stop` writes nothing to GitHub, and `relay-control` starts no daemon.

What the proxy route does not prove: the reviewer acts under the implementer's identity, so no check of this run shows a separate reviewer identity on GitHub.
A run that must show the review App acting as itself takes the broker route.

- The role Apps, by one of two routes (The GitHub route).
  On the broker route, where `SINGLE_NODE_REVIEW_APP_ID` and `SINGLE_NODE_REVIEW_APP_SECRET` are both set, both Apps take their installation tokens from the secrets broker's `github-app` secrets through `token_command`, as a deployed daemon does.

  The two review inputs name the review App, which must be another App: GitHub refuses an App's approval of a pull request that App opened.
  On the proxy route, where neither review input is set, both roles act as the implement App, the deployment's own or `SINGLE_NODE_IMPLEMENT_APP_ID`.
  The Airlock transport uses the broker's proxy profiles, and the release transport uses the default implement App release profiles.
  One review input without the other is refused by name, and no value is printed.

- With `--expect two-merges` and in `relay-control`: OpenSSL and a read of the test repository for the [loopback App adapter](docs/lib/single-node-dispatch-github.md), which uses it for real GitHub reads for scratch Dispatch's delivery intake and check comparisons.
  On the broker route that read is the implement App's direct broker read profile (`SINGLE_NODE_IMPLEMENT_APP_SECRET` with `_READ` appended), narrowed to the test repository.
  On the proxy route the adapter takes `GITHUB_READ` through the Airlock transport or `LEGION_IMPLEMENT_APP_READ` through the release transport.
  The adapter does not require a live App private key, and it forwards no write.

- `SINGLE_NODE_REPOSITORY`, the test repository, which must be `sjawhar/legion-smoke` (the default): the run opens, merges and deletes GitHub objects there and refuses any other repository (`check_repository`).
  `SINGLE_NODE_EVIDENCE_DIR` is the evidence directory (a fresh one under `TMPDIR` by default).

On the proxy route a run whose airlock guard fired also holds `pane-endpoint-violation.txt`, which says why.

It stops the airlock guard of the proxy route, then what can write to the test repository: the relay, the daemon, and every pane by its process group, so an agent's `git push` in flight ends before the GitHub read-back.

## `staging-run.ts`

- `watch` accepts exactly one of `--until STATUS`, `--until-role ROLE`, `--until-event TYPE`, or `--until-plan`.

  Dispatch refuses an `N` above the number of the issue's last event.

`issue.json`, `events.json`, `steps.json`, `role-holders.json`, `issues.json`, `daemon.json`, `results.json`, `results.txt`, `handoffs.json`, and `handoff-bodies/` retain the actual Dispatch responses.
`events.json`, `handoffs.json`, each `sessions/ID-messages.json`, and the `checks` of `results.json` hold the rows of every page that Dispatch answered, without the page's own fields.
`issues.json` is the first page, of at most 250, of the project's open issues; its `total` says how many there are.

## `write-counts.sh`

A wrong build that changes the migration is built without the baselines that cover it: a server refuses to start with a baseline whose covered file changed, and an empty database takes the baseline's SQL in place of the file.

The script stops every driver still running when it exits, and each driver stops its servers; a server that exited before its driver stopped it, or exited any way other than by the SIGTERM the driver sent, fails its case with an error, which holds the last error of the server's log where the server never served or exited while the driver waited for its triggers.
