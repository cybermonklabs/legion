# approved-version-news.sh

One approval opens the gate for a root's spec and Verification document.
Part one proves that an approved change reaches the reviewer in its open turn, names what changed, and settles at turn end without moving the issue.
Part two uses real Oh My Pi panes and a real model to prove how agents tell and answer that news.

## Run it

Run part one without model credentials:

```sh
bazel test --test_output=all //scripts:approved_version_news_test
```

Bazel starts its own PostgreSQL and broker and supplies the compiled daemon test and Dispatch server.
The target runs `--part one`, requires all 53 assertions, and keeps the logs in the test's undeclared outputs.

To run part one directly or plant its fault, use a Linux checkout with Go, Git, Jujutsu (`jj` 0.38 or later), Bash, tar, awk, Python 3, and libpq.
Set `pg_dsn` to a connection string for a loopback PostgreSQL server with pgvector and a role that can create and drop databases.

```sh
LEGION_TEST_PG_DSN="$pg_dsn" bash scripts/e2e/approved-version-news.sh --part one
LEGION_TEST_PG_DSN="$pg_dsn" bash scripts/e2e/approved-version-news.sh --part one --control
```

The first command must report 53 of 53 assertions and no part two.
The control runs the same driver against a rebuilt daemon and returns 0 only when the planted fault breaks the changed-section assertion.

Run both parts for the full `c-live` check:

```sh
LEGION_TEST_PG_DSN="$pg_dsn" LEGION_OMP_PATH=/opt/omp/bin/omp \
  ANTHROPIC_BASE_URL="$model_gateway_url" APPROVED_VERSION_NEWS_MODEL_KEY_FILE="$model_key_file" \
  bash scripts/e2e/approved-version-news.sh --part both
```

Both parts also run if `--part` is omitted.
Part two needs Bun and tmux, and the checkout must contain the Git history of its prompt baseline.
`APPROVED_VERSION_NEWS_STEP`, `APPROVED_VERSION_NEWS_ARM`, and `APPROVED_VERSION_NEWS_RUNS` select a measurement of part two; a measurement reports `MEASURED`, not `PASS`.
On a direct run, the `arguments` check refuses an unset or non-loopback `LEGION_TEST_PG_DSN` before building.

Part two also needs `LEGION_OMP_PATH` (an executable), `ANTHROPIC_BASE_URL` (the model gateway) and a model key, each refused with exit 2 when it is missing; part one needs none of them.
The model key is the key in the file `APPROVED_VERSION_NEWS_MODEL_KEY_FILE` names (default `/var/run/model-gateway-key/key`, where a Legion role pod mounts the gateway's key).
Where that file holds no key, `APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE` names the audience the cluster model gateway takes a pod's identity token for, and part two runs on the pod's own Google identity token for that audience in its place:
a Kubernetes Job of the cluster's `builds` namespace that carries the deployment's gateway label (`<deployment domain>/model-gateway: "true"`) holds no key, and signs in to the cluster model gateway with that token.
The GKE metadata server mints the token, which lasts an hour, and `curl` fetches it.
The `gateway-token` check mints it into a key file of the run's own scratch, mode 600, before anything is built, and a refresher in the background mints it again whenever the token in that file has 40 minutes left (`gateway_keep_seconds`), until the script ends;
a mint that fails is said in the transcript and tried again 30 s later.
The driver's counting proxy reads the key file at each model request of part two and adds the key to the request it forwards, so a request made late carries the token minted last.
Each pane holds only a placeholder, so a session that prints its environment shows no key.
No key and no token is printed.
Part one's broker is the run's own, as for [`child-adoption.sh`](./child-adoption.md#child-adoptionsh).
The run around each driver is [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s four checks.
The script makes that run in a subshell of its own, so that it can read the run's outcome and the driver's output.
The script prints the last line itself, through [`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh).
That line reads PASS, the control's verdict or `MEASURED` only for a run that reached one of the script's two ends, each of which calls `run_end`: the exit of a run of part one alone, or the script's last statement.
A run a signal ended reads `FAIL at <check>`, naming the check it stopped in, since bash runs the exit trap with status 0 then, and keeps the signal's status;
an `exit 0` before either end reads FAIL and exits 1.
A refusal inside the lib, exit 2, is the script's exit 2 too.

| check | what it holds |
| :--- | :--- |
| `arguments` | Valid flags and a loopback PostgreSQL connection. The sealed driver runs only unmodified part one. The checkout control requires its patch to apply before anything is copied or built. Part two needs the pinned Git prompt baseline and the model inputs above. |
| `gateway-token` | If part two uses a pod's identity token, mint one with more than 40 minutes left and write it to a mode-600 file. The refresher renews it at that threshold, retries a failed renewal after 30 seconds, and stops when the script exits. |
| `plan` | when part two runs, before part one: part two's driver, built from this checkout with `-tags e2e` (`build_daemon_driver`), the one build both parts then run, prints its plan under `-part-two-plan` and makes no run, with no `LEGION_TEST_PG_DSN`, so it makes no database (`driver_plan`): a `plan step <word> <name> <arm>…` line for each step, in order, and `plan runs <n>`; it is read once with no pick, the plan of a full run, and, for a run that picks, once more with the run's pick; a pick the driver refuses (`plan refused: …`, a value that names no step, no arm or no count) is refused with exit 2, in the driver's words; a driver that prints no plan, or a plan of no step, a step of no arm or of an arm other than `head` and `base`, or no count, fails the run; `head_only` holds the measurement that retired each base arm, which the driver does not know, and the plan of a full run must agree with it (`check_plan`): a step the plan makes in the head arm alone that `head_only` holds no measurement for, a step it makes in both arms that `head_only` holds one for, and an entry of `head_only` for a step the plan does not make each fail the run, naming the step |
| `control-tree` | with `--control`: [`copy_checkout`](./lib/copy-checkout.md) copies the working files into a scratch tree under `TMPDIR`, removed on any exit; the script applies the control's patch there with `git apply` and notes its SHA-256 checksum |
| `prerequisites`, `broker`, `driver`, `proof` | [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh) uses the Bazel driver when supplied; a checkout run builds the driver with `-tags e2e`, from the patched copy for the control. It runs `TestAnApprovedVersionReachesItsHolderLive` for part one and `TestRealSessionsTellAndAnswerANewVersionLive` for part two. Both parts share one build and part two's deadline is 20 minutes plus 9 minutes for each planned run. |
| `assertions` | each step of part one printed its `ok` line and as many `   assert <step>: …` lines as the script's `part_one_checks` says it makes, 53 in all; the count is made before the run's status is read, so the last line of a failed run names it too |
| `control` | Part one fails at `a2-the-reviewer-is-told-the-changed-sections` after six checks hold, with the changed-section assertion's own words. A pass, build failure, missing output, timeout before the assertion, or any other failed assertion does not count. |
| `key-leak` | once part two ran: nothing of the model key occurs in the evidence directory, counted with `grep` reading what it looks for from a pipe or a file, so only the count is printed: a key file's first 8 characters, or, for a key file's key that is a JWT, its header, the part before its first dot (`key_leaks`, [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s), or, for the identity token, the header of each token the run minted, which names the key Google signed it with and opens every token signed with that key, since a JWT's first 8 characters are those of every JWT whose header names its algorithm first; a key file it can no longer read, or that holds nothing, fails the check, naming the file |
| `part-two` | passed by a run of part one alone, which says part two did not run; otherwise, for each step the driver's plan of this run makes and each arm it makes that step in, `<step> <arm>: <p> of <n> runs that reached the assertion passed`, counted from the driver's `run <step> <arm> <n>: PASS` and `FAIL:` lines against the plan's count of runs, with each `SETUP:` or `HARNESS:` run named and not counted; every head run reached its assertion and passed, and a head run that did not fails the check, which names that run's line; the base arm bites for a step where a base run failed at its assertion, and a base arm that passed every run that reached its assertion is `no control` for that step, which the last line says and which fails nothing, as is a step whose base arm the pick leaves out; `a4` and `answers`, which a run that picks no arm makes in the head arm alone, each read `<word> head <p>/<n> (head only: …)` with the measurement that retired its base arm (its entry of `head_only`, `head_only_why`); a setup failure never makes the control bite; a run that sets any of the three variables that pick part two's runs reads `MEASURED` in place of PASS, and its part of the last line opens `a partial run picked by <each variable it set>`, then names each step and arm of a full run's plan the pick leaves out and its count of runs of each arm where it is not a full run's (`pick_said`) |

## Part one

Nothing of the approval path is stood in for.
The driver runs the real `packages/envoy` Dispatch server on a database of its own, built by Bazel for the sealed test and built from the checkout for a direct run.
Its events go to the run's `nats-server` (`NATS_URLS`), and it takes the trusted identity header and the agent token the daemon presents.
This is the form `startScratchDispatchWithNATS` starts.
The driver starts it through the options that helper wraps, so that Dispatch runs in the checkout the script names and writes `dispatch.log` beside the daemon's log.
The person `smoke` approves every version through `POST /api/v1/artifacts/{id}/reviews`, which answers the approval request open on the document, when there is one, for every document it names.
Each tree's architect opens its approval request through `POST /api/v1/artifacts/{id}/approval-requests`, the route `dispatch request-approval` calls, with `include_verification` for a tree with a Verification document, and writes each new version through Dispatch's own edit route, `POST /api/v1/artifacts/{id}/edits`, as its session.
The daemon is the whole daemon, booted through `run`, the function `legion start` calls, with `dispatch_url` at that server, and hears every document event Dispatch publishes over JetStream, as it does in production.
The first run gates `root-issues` and drives the first seven steps; the eighth stops it and boots a second daemon on a configuration, a database and a Dispatch project of its own, gating nothing, against the same Dispatch.
Every member of every tree is seeded in the daemon's store in its phase, as every daemon test seeds its fixture: an admission slot, its tree's lifecycle open under the workflow, and an open pull request unless it stands in `admitted`.
These are what the daemon's start path reads, and it writes none of them.
The claims, their phases rows and their entries are that path's own, so every holder a step tells stands where production's holders stand.
Each root is recorded at `admitted` and its architect is started as admission's promotion starts it (`workflow.Engine.StartArchitect`, which raises the architect's entry and queues its start).
The root is then moved to the phase its step needs, and each member's phase worker is started as the promotion of a mid-phase member starts it (`Engine.StartPromotedWorker`, which raises that role's entry).
The booted daemon's outbox runs each start: it creates the claim and queues its task at the start's entry.
Before the first step, the boot waits for each claim to take that task, and checks that each stands at an entry of 1 or more of its role's phases row, given that entry.
A claim that stands anywhere else fails the run as `FAIL setup: …`, naming the claim and both numbers.
Where the schema holds the told record (`design_news_told`), each member seeded in a phase with work takes a holder row that the driver writes by hand: version 1 of each document its tree registers.
The start path cannot write that row here: its raise of an entry writes the row from the tree's gate as it stands, and each gate is registered and opened in its own step, after the boot.
So the seed checks each row against the row the start path writes for the same holder while its tree's gate stands approved at version 1, read in a savepoint that is rolled back once the row is read.
A difference fails the run as `FAIL setup: …`, naming the issue, the field and both values.
A daemon from before that record has no such table, and nothing is seeded or checked there.
No session of part one runs the `legion` plugin or writes a transcript, so part one has no contract refusal of the plugin to read, which part two fails a run on.
A2 runs first, and each gate is registered and opened in its own step, by its architect's `register_gate` and the person's approval, so the negative control's planted fault fails A2 before any other step reads the news.
Each role is brought to ready over the daemon's worker stream as its pane's shim brings it, answering the negotiation and the state probes, taking each task the daemon publishes to its role as the card the package's `noticeListener` hands its session, writing that card on the worker stream as Oh My Pi does, working a task that reaches it in no turn as one turn and reading one that reaches it in a turn of its own in that turn, and opening a turn of its own where a step needs one running;
it calls the daemon's routes with grants minted for its registered session: `register_gate`, `handoff_complete` and `request_backward_move`.
Every check that holds prints `   assert <step>: …`, which the script counts, and the first that does not prints `FAIL <step>: …`;
a failure outside the checks, such as the harness's read of a daemon that died, prints `FAIL <step>: the step stopped on the failure the test log above names`, in words of no check;
every wait is bounded and its failure names what it waited for and what it last saw;
and every check that nothing arrives watches a window, from the act it is about until three seconds past a delivery of the same run, in which that delivery arrived.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `a2-the-reviewer-is-told-the-changed-sections` | Two roots in `reviewing` register their specs. The person approves version 1 of each, then approves version 2 of the first root's spec, changing `## Design` while its reviewer is in a turn. | Both gates open at version 1. The first gate closes at version 2 and opens at approval. The reviewer's session takes the matching news card while the turn still runs. It names `"Design"` and versions 1 and 2, not `"Summary"`. Turn end settles the delivery. The issue stays in `reviewing` until `request_backward_move` moves it to `implementing`. The second root's reviewer and architect receive nothing in the same window. |
| `a1-one-request-opens-both-rows` | a root in `admitted` with a Verification document: its architect's one approval request with `include_verification`, `register_gate` of `criteria` and then of `spec`, the person's one approval of the spec, then version 2 of the Verification document | the ask names both documents at version 1; `GET /legion/v1/state`'s `gatedSteps` both registered and `waiting`, then both `approved`, with the root released into `planning`; then `criteria` waiting at version 2 with version 1 approved, `spec` still approved |
| `a3-a-checks-change-reaches-accepting-and-implementing` | a root in `accepting` and a root in `implementing`, each registering both documents, the second's spec holding an open ask block: the person's answer to that block, which Dispatch writes as version 2 and approves by carrying the approval before it; in that window version 2 of the first root's Verification document, changing its check, approved; then the same of the second root's | the second root's `spec` row open at version 2; the root architect, which holds the first root in `accepting`, sent a task naming the changed check and versions 1 and 2, at the entry the start path gave it, the root still `accepting` three seconds on; the second root's implementer and architect sent nothing in that window; then that implementer sent a task naming its changed check and versions 1 and 2, and no spec section |
| `a5-the-tester-passes-and-the-reviewer-is-told` | a root in `testing` with no child: version 2 of its Verification document is approved while the tester works; its handoff passes before its next step takes the card, then its turn ends; on a second tree with a child in `testing`, the root's updated Verification document is approved, then the child's tester passes | the news reaches the first tester's open turn and names the changed check and versions 1 and 2; its pass returns 200 and the root moves to `reviewing`; the reviewer's start names the same check and versions, and the tester gets no second task in that window; the second tree's child moves to `reviewing` without its reviewer's task naming a root check or change |
| `a6-a-merged-root-is-told-nothing` | a root in `merging` with its child in `reviewing`, registering its spec alone: GitHub's close of the root's pull request as merged, a `notifications.github.…pr.<n>` envelope as Envoy relays the webhook; then version 2 of the spec, approved; then the merger's `request_backward_move` to `implementing` | the merge recorded and the root in `verifying`, its close waiting for the child; the child's reviewer sent a task naming `"Design"` and versions 1 and 2; the merger sent nothing in that window; the move refused `BACKWARD_REFUSED`, since no role runs `verifying` and a merged change never moves back, the root still `verifying` |
| `a7-the-merger-waits-then-reads-the-opening` | two roots in `retro` registering both documents: version 2 of the first one's Verification document, which closes its gate; both implementers' completions of retro; then the person's approval of version 2 | both in `merging`; the second's merger launched, and in that window the first's merger not launched; after the approval the first's merger launched, brought to ready and sent a start task holding its own text, a blank line, and then `The design gate of <root> opened`, naming the changed check and versions 1 and 2 |
| `r6-only-the-root-is-told-of-its-checks` | a root in `retro` with a child in `implementing` and a child in `testing`, registering both documents (a root in `implementing` with an open child would wait in `awaiting_children`): version 2 of the root's Verification document, approved | the root's implementer sent a task naming the changed check and versions 1 and 2, and the root's architect a summary naming the same, each at the entry the start path gave it; neither child's worker sent any task in that window |
| `off-the-daemon-sends-nothing` | the second daemon, under `gates.design: off`, with a project of its own and `acme/gadgets` on each tree's root: two trees' architects register their specs, the first tree's root in `retro` with a child in `reviewing`; version 2 of the first tree's spec, approved; the second tree's tester writes its `test` handoff and passes | each gate approved at version 1 at its registration, with no person asked; the approval's `artifact.approved` event in the daemon's `processed_events`; the reviewer the pass launches sent its task; the first tree's architect, implementer and child reviewer sent nothing in that window |

What part one stands in for lies outside the approval path:
the broker is a native `nats-server`;
GitHub is a REST stand-in of the driver's own, `versionNewsGitHub` (each repository with default branch `main`, as the package's `repositoriesGitHub` answers it; the ref of `main`, which each launch of a role reads before its repository role file; the pull request of each member seeded in `testing` or `reviewing` open at its head, a full commit ID, on a base tip of its own, which the launch of a reviewer reads its base from; every other request answered 404);
the Apps' tokens are placeholders; Envoy's listener is the package's `noticeListener`, which stores each task the daemon publishes to a role for the session that holds the role and hands it to that session;
and no agent runs: each claim is launched by the package's fake runtime, which provisions its own workspace.

## The base and the negative control

Part two's prompt baseline is `e3152081a4c3`, the first parent of the pinned commit `b537812fb53d` (`news_base`).
Part two's base arm launches its panes with the role prompt files archived from the base.
A commit hash names one tree for good, so no later edit of the prompts, and no later commit of main, moves the base.
The script resolves that revision from `news_change` directly, without searching history for production prompt words or reading them from Go constants.
The base is a fixed commit rather than the merge base with `origin/main`: the merge base of a branch merged forward past `news_change` holds that change, so its prompts are the head's.
The base alone proves no negative control: the observed base outcomes determine whether it bites.
Part two needs the checkout's history down to the base, which a shallow clone lacks.
The `arguments` check refuses with exit 2 a run of both parts from a clone that holds no `news_change`, a `HEAD` whose history does not hold it, and a `news_change` whose parent the clone lacks, without selecting another revision.
The refusal of a clone that lacks the history says to fetch it (`git fetch --unshallow`), and the refusal of a `HEAD` that does not descend from `news_change` says to run from one that does; each adds that `--part one` needs no base.

Part one's negative control is a fault planted in this checkout's daemon: `scripts/e2e/controls/approved-version-news/no-changed-sections.patch` takes the `Sections:` line out of the news a holder is sent (`changeLines` in `internal/workflow/design_news.go`), so the news of a spec version names no changed section.
`--control` first checks that the patch applies to this checkout (`git apply --check`), and fails the run before anything is built where it does not.
It then uses [`copy_checkout`](./lib/copy-checkout.md) to copy the working files into a scratch directory under `TMPDIR` and applies the patch there with `git apply`.
It builds and runs part one from that copy, daemon, driver and Dispatch, so nothing in the source checkout changes and the control differs from a run of part one by the fault alone.
A2's first six checks hold under the fault, the news reaching the reviewer in its running turn among them, and its seventh, that the news names `"Design"`, fails.
The script reports the control as biting only for that failure in that check's own words: `the reviewer of <key>'s task names …, want the changed section "Design", not the unchanged "Summary", and versions 2 and 1: …`.
A failure there in other words, such as the line the driver prints when its harness fails because the daemon died, is `no control`, and so is a failure at an earlier check or step.
`--control` runs part one alone: the control is part one's, and part two carries a control of its own, its base arm.
`//packages/daemon/internal/workflow:control_approved_version_news_no_changed_sections` applies the patch to a copy of the package and compiles it, so a change that stops the patch applying fails a pull request rather than the next control run ([control patches](./control-patches.md)).

## Part two

Every part a session touches is the real one.
Each pane is a real `omp --mode rpc` (`LEGION_OMP_PATH`) under the real `legion worker-shim`, started by `internal/daemon/localruntime_live_test.go` as for [`role-prompt-rule.sh`](./role-prompt-rule.md#role-prompt-rulesh), with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` packed into an Oh My Pi profile of the run's own, and this checkout's `dispatch` first on its `PATH`.
Its model is the real one: the gateway `ANTHROPIC_BASE_URL` names, reached through a proxy of the driver's own that counts each model request and keeps nothing of it, with `APPROVED_VERSION_NEWS_MODEL` (default `claude-opus-5-5`) for every model role at the `xhigh` thinking level, the fleet's own model and level.
The prompts are written for the model the fleet runs, so a cheaper one measures that model rather than the prompts: on `claude-sonnet-5-5` at `medium` the head arm's architect wrote the child's version 2, named the rule against an approval request, and sent no message.
The driver's counting proxy reads the key file at each model request and adds the key to the request it forwards.
Each pane's `ANTHROPIC_API_KEY`, which the profile's `apiKey: ANTHROPIC_API_KEY` reads, holds only a placeholder, so a session that prints its environment shows no key.
The script exports no key, and it unsets the caller's `ANTHROPIC_API_KEY` before either part, so no build, broker or service holds one.
`key-leak` counts the key's first 8 characters in the evidence directory, or its header where the key is a JWT.
The panes register with a real Envoy listener, `packages/envoy/cmd/listener`, claim their roles at it and publish to it.
The listener runs on a broker of the driver's own, `natsd` (`packages/envoy/internal/testnats/cmd/natsd`), as [`envoy-session-delivery.sh`](./envoy-session-delivery.md#envoy-session-deliverysh) runs them.
The reason is that the listener is built and tested against the checkout's nats-server, and the lib's pinned broker is an older one.
The lib's broker still starts, and part two leaves it idle.
Dispatch is the real server, on that broker, with the person `smoke`.
Each run boots the whole daemon on a database, a state directory and a Dispatch project of its own.
It runs on the loader's own defaults, which `testConfig` (`internal/daemon/daemon_test.go`) gives every daemon it builds, so the state a pane's `legion` tool reads is one the daemon API contract describes.
The daemon's own notices go to the package's `noticeListener`, and its tasks go, through a front of the driver's own (`paneEnvoyOn`, in `internal/daemon/live_agent_proof_test.go`), to the listener every session registers with, so a session hears the daemon only as the tasks published to its role, each an Envoy card, and every other Envoy message it reads is another session's.
The runtime starts only the claims a run seeds, so a phase the daemon starts after a step's act, such as the implementer a stale reviewer's move back starts, runs no session.

Each run seeds its trees where production's trees stand mid-run, through the daemon's own start path, as part one does.
The issues, their pull requests, gates, slots and lifecycles are written through the store, each issue with the Dispatch status of the phase it stands in (`workflow.PhaseStatus`, so `needs_review` in `reviewing`), which the boot's status repair then has no cause to rewrite.
Each role the run seeds is then started by the function part one's seed starts its claims with (`startRoles`):
a root's architect as admission's promotion starts it (`workflow.Engine.StartArchitect`), a child's own architect as the child's first phase start starts it for every child the daemon starts (`Engine.StartFirstPhase`, which queues the plain start `childArchitectStart` builds), and a member's phase worker as the promotion of a mid-phase member starts it (`Engine.StartPromotedWorker`).
Each start of a root's architect or of a worker raises its role's entry on the role's phases row; the plain start of a child's own architect raises none and carries no task.
A worker's raise also writes its issue's holder row of the told record (`design_news_told`), from the gate the seed wrote.
Each claim is a launch the daemon before the boot began and never recorded, which the boot relaunches.
That daemon's outbox ran each start, and every other row a child's first phase start queued (the row that creates its branch, the notices of its move into `planning`), so the seed takes those rows off the queue, names them in a note, and writes the claim as the start leaves it, given the start's entry.
A holder whose step needs a task of its own holds that task at that entry, in place of the start's own resume task:
the `a4` and `off` holders an order to wait.
Each `answers` reviewer holds the start's own task instead, as the start path stores it, the phase's resume task ending with its review round's two sentences, with a note of the step's before those two sentences: that the proof runs no GitHub, what its pull request changes (the reader fetches one page on each call), that its review read that change against version 1 of the spec, and an order to wait.
The note names no section of the spec the review rests on, so whether a new version makes the review stale is the reviewer's own judgment of the change against it.
A root architect took its start's task before the boot and holds none, so its first prompt is the operator's task, except `a4`'s, which holds an order to wait and the word that the operator reviews its child's versions in its place, and `answers`', whose first prompt is the daemon's news summary of version 2; a child's own architect was given none, and its first prompt is the operator's task.
A root's architect row of the told record comes from its tree's first opening, which the seed does not run.
So the seed writes that row by hand and checks it against the row that opening writes, read in a savepoint that is rolled back.
Before the boot, the seed checks each claim by part one's rule: it stands at an entry of 1 or more of its role's phases row, given that entry, and it holds its task at that entry.
A child's own architect is held to its plain start's rule instead: no entry on its phases row, given none, holding no task.
A seed that differs, in a claim or in the architect's row, stops the run as `HARNESS` before any pane starts, and the test log names the claim or the row, the field and both values.

There are two arms.
The head arm launches each pane on the role prompts the daemon snapshots below its state directory at boot (`prompts.New`).
The base arm gives each pane the role prompt parts from the archived base commit, in the order that commit composed them.
The head and base arms use the same daemon.
The base arm changes only the role prompt input to its launcher.
The addressing the daemon appends after them, and the skills the plugins carry, are this checkout's in both arms.
Each run reads its panes' prompts back from the files their own command lines name, and stops the proof as `HARNESS` when a pane does not open with its own arm's role text, or when one arm's role text opens with the other's, since the base arm would then be no control.
A prompt file that is empty or holds only whitespace fails the harness in either arm.
These checks read no production prompt words.

Each arm in the default plan runs three times, with separate issue trees and an eight-minute bound for each run.
The default plan includes only the head arm for `a4` and `answers`.
The base prompts already tell a child's architect to tell its workers about a version once its parent approves it, so they do not distinguish the `a4` arms.
Both `answers` arms receive the same closing rule in the daemon's news task (`holderRule` in `internal/workflow/design_news.go`): move back with the version and change when the work is stale, or comment with the version and reason when it is current.
The final line explains both head-only cases from the script's `head_only` table.
The steps, the arms each runs in and the count of runs are the driver's step table's alone (`sessionsSteps` and `pickSessions`, in `internal/daemon/approved_version_news_transcript_test.go`).
The driver prints them as its plan before its first run, and under `-part-two-plan` prints the plan and makes no run, which the script's `plan` check reads before part one: the script keeps no copy of the table.
A measurement is the one fact the driver does not know, so the `plan` check fails the run, naming the step, where the table and `head_only` disagree.
`off` is the only step whose default plan includes a base arm.
A run prints `== <step> <arm> <n>`, its evidence, read from the sessions' own transcripts (each tool call and its arguments, and each Envoy message and task a session was given), and `run <step> <arm> <n>: <outcome> … in <s>s, <n> model calls`.
The outcome is `PASS` or `FAIL` for a run that reached the step's assertion, and the script counts these for the arm.
It is `SETUP` for a run that stopped before its assertion: a holder that did not end its start turn in the run's bound, a reviewer the daemon never gave its news, an architect that did not write the version the operator's task asks for, or, in `a4`, a child's architect that did not tell its parent of that version, so that no parent reviewed it.
The assertion of the a4 and `off` steps is the telling of that version, which the head's prompt puts to a child's architect only once its parent's review approved it, so a run in which it was never written, or never reviewed, never tried the telling, in either arm.
It is `HARNESS` for a run the harness failed, before or after the step's own outcome, which ends the proof in either arm.
The driver prints a run's line after it ends the run's sessions, keeps their transcripts and stops the run's daemon, so a fault in any of these steps makes the run `HARNESS` too.
A run is `HARNESS` too when a session's transcript holds a tool result in which the plugin refused a daemon answer (`<method> <route> answered <status> with a body the daemon API contract does not describe: …`).
That session's `legion` tool could not read the daemon, so the run says nothing about the prompts, and its line names the session.
The script does not count a `SETUP` or `HARNESS` run, so such a run never makes the control bite.
A head run must reach its assertion and pass: one that stopped before it fails the proof, and the `part-two` check names its line.
The driver ends its sessions at the run's outcome, copies each transcript to `transcripts/<step>-<arm>-<n>/`, and stops at the first head run that does not pass, since the proof then fails whatever the rest show.

| step | driven by | passes when |
| :--- | :--- | :--- |
| `a4-the-architect-tells-the-child-reviewer` | under `root-issues`, a root waiting in `admitted` with its root architect live, its gate open at version 1, and its child in `reviewing` under a live reviewer and a live architect of its own, with a Verification document of one check; the operator's task (`POST /legion/v1/operator/claims/{token}/deliver`) asks the child's architect to write version 2 of that Verification document with `dispatch doc-edit`, and says where each issue of the tree stands; both arms' prompts tell it to tell its parent, the root's architect, of the version, and once it has, the proof reviews the version in the parent's place: a `dispatch comment` on the child as the parent's own session, `Spec review of version 1 of the spec of the child issue that builds a reader that pages (dispatch://<child>), by the architect of the parent issue that delivers that reader (dispatch://<root>): approved` and `Verification document v2` with a reason, and an Envoy message from that session to the child's architect's role topic, `<root> review of <child>: approved, spec v1 and Verification document v2`, naming the comment; the root architect's start task says the operator reviews the child's versions in its place, so the version gets one review | Dispatch holds that version 2, and the child's architect's transcript holds its `envoy_publish` to its parent's role topic naming version 2 of the Verification document, or the run is `SETUP`; then the reviewer's transcript holds an Envoy message naming version 2 and the change (the check `c-reader-pages`, or its new words); the child's architect's transcript holds its own `envoy_publish` to the reviewer's role topic naming the same; the child holds no approval request |
| `off-the-architect-tells-the-holders` | under `gates.design: off`, a root in `retro` and its child in `reviewing`, each under a live holder, the child with a live architect of its own (a root in `implementing` with an open child would wait in `awaiting_children`); the task asks the root's architect to write version 2 of the root's spec, changing its `## Design` | Dispatch holds that version 2; each holder's transcript holds an Envoy message naming version 2 and the change (its new words, `two pages`, or the heading as the news names it, `"Design"`, or as the spec writes it, `## Design`; the bare word "design" is not enough); the root architect's transcript holds its own `envoy_publish` to that holder's role topic naming the same |
| `answers-a-stale-reviewer-moves-back-a-current-one-comments` | under `root-issues`, two roots in `reviewing`, each gate open at version 1, each with its own architect, started as admission's promotion starts every root's, and a live reviewer, whose start task is the start path's own with the note above; once all four have ended their start turns, a version 2 of each spec, written as its root architect's own session, one changing `## Design` and one changing `## Later work` alone, which `smoke` approves, and the daemon sends each reviewer its news and each architect its summary; in the head arm alone, its base arm retired (above) | the first reviewer's `request_backward_move` names version 2 and moves its issue back; the second reviewer writes a comment of its own on its issue naming version 2 (one its architect writes does not count), stays in `reviewing` and makes no move |

`internal/daemon/approved_version_news_transcript_test.go` holds the driver's reads of a transcript, its read-back of the parent's review, the rules that pick the word a run's line prints, and the steps, arms and plan each pick makes.
An `envoy_publish` counts when it is the tool's own call, a write to its `xd://` device, or eval code that calls it, to the holder's role topic, naming version 2 and the change.
A publish to another topic, an `envoy_send`, a `dispatch comment`, and a message without the version or the change do not count.
The parent's review `a4` posts reads back as an approval only when a comment on the child holds the review line, `Spec review of version <n> of the spec of <words> (dispatch://<child>), by <words> (dispatch://<parent>): approved` or the older `Spec review of <child> v<n> by <parent>: approved`, and a line opening `Verification document v2`; a review that requests changes, one of another version, one by another issue's architect or of another child, and a sentence quoting the form do not, and a review the proof posts that does not read back fails the run's harness.

Three variables narrow part two to the runs one measurement needs, and the script passes them to its driver, which reads them (`pickSessions`) and prints the plan they make: `APPROVED_VERSION_NEWS_STEP` names one step by its word (`a4`, `off` or `answers`), `APPROVED_VERSION_NEWS_ARM` the one arm (`head` or `base`) every step it keeps runs in, a retired base arm among them, and `APPROVED_VERSION_NEWS_RUNS` how many runs each arm makes of each step.
Each left unset keeps every step, each step's own arms (the head arm alone for `a4` and `answers`, both for `off`), or three runs.
A value the driver refuses is refused with exit 2 in the `plan` check, in the driver's words.
The last line then names only the steps and arms the pick keeps, each counted against its count of runs, and a step whose base arm it leaves out is `no control`.
A run with any of the three set is a measurement, a partial run: its last line reads `MEASURED` in place of `PASS`, so it is never recorded as `c-live` passing, whatever variables a shell kept from an earlier measurement.
Its part of the line opens with the pick, then names each step and arm of a full run's plan that the pick leaves out, and its count of runs of each arm where it is not a full run's three.
A head run the pick makes that does not reach its assertion and pass still makes the line `FAIL`.
A measurement that reaches its end exits 0, as a control that bites does.
The run is made to read the counts on its line, such as how often a base arm passes; a base arm that fails at its assertion is one of those counts, not a failure of the run, and no exit status could carry the count.
To measure `a4`'s base arm ten times, run the following command. Use `APPROVED_VERSION_NEWS_STEP=answers` for `answers`:

```sh
APPROVED_VERSION_NEWS_STEP=a4 APPROVED_VERSION_NEWS_ARM=base APPROVED_VERSION_NEWS_RUNS=10 \
  LEGION_TEST_PG_DSN="$pg_dsn" LEGION_OMP_PATH=/opt/omp/bin/omp \
  ANTHROPIC_BASE_URL="$model_gateway_url" APPROVED_VERSION_NEWS_MODEL_KEY_FILE="$model_key_file" \
  bash scripts/e2e/approved-version-news.sh
# → "approved version news e2e: MEASURED in <n>s (assertions: 53/53; part two: a partial run picked by APPROVED_VERSION_NEWS_STEP=a4 APPROVED_VERSION_NEWS_ARM=base APPROVED_VERSION_NEWS_RUNS=10, leaving out a4 head, off head, off base, answers head, with 10 runs of each arm in place of 3: a4 base <p>/<n> (…); model calls: <n>, evidence: <dir>)", exit 0
```

`APPROVED_VERSION_NEWS_EVIDENCE_DIR` sets the evidence directory.
It defaults to a fresh directory under `TMPDIR` on a direct run and to `TEST_UNDECLARED_OUTPUTS_DIR` in Bazel.
Each `part-one.*` and `part-two.*` subdirectory keeps the transcript, `nats.log`, `daemon.log`, `dispatch.log`, and `proof.log`.
Part two also keeps `natsd.log`, `listener.log`, the pane output in `panes/`, and the individual session transcripts in `transcripts/`.
