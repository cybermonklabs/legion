# approved-version-news.sh

- `approved-version-news.sh`

  one approval request covers a root's spec and its Verification document, and an approved new version reaches the worker holding each affected issue's phase, naming what changed, without the daemon moving an issue or stopping a turn (dispatch://INFRA-175's check `c-live`).
  Part one is a driver with no agent, against the real Dispatch server this checkout builds, its events on a `nats-server` of the run's own, and the whole daemon `legion start` boots, over a PostgreSQL the caller names:
  the news of an approved spec version waits behind a reviewer's open turn, then names the changed section and both versions, and the issue stays in reviewing until the reviewer's `request_backward_move`;
  the owner's completion and an approval of both documents open the design; a later Verification draft leaves it open;
  an approved check change reaches the holder responsible for it, and neither a draft nor approval on an unrelated issue holds back its merger;
  an answered ask block, a merged root and a daemon under `gates.design: off` send nothing, each in a window a delivery of the same run arrives in.
  Part two is real Oh My Pi sessions on this checkout's role prompts and on the base commit's, three runs of each of three steps in each arm it runs in, `a4` and `answers` in the head arm alone since each one's base arm passed every run of the measurement that retired it, so `off` is the one step whose control can bite at its base:
  an architect that writes a new version tells the holders with its own Envoy message, a child's own architect once its parent's review approved the version, and a reviewer told of an approved version moves its issue back when its review is stale and comments when it is current.
  The steps, their arms and the count of runs are the driver's step table's, which the driver prints as its plan and the script reads.
  `APPROVED_VERSION_NEWS_STEP`, `APPROVED_VERSION_NEWS_ARM` and `APPROVED_VERSION_NEWS_RUNS` narrow part two to one step, one arm and a count of runs, so one command measures one arm.
  Such a run is a measurement, and its last line reads `MEASURED`, never `PASS`.
  A run of both parts is the default, and `--part one` runs part one alone.
  `--control` runs part one with the reviewer's approved news held in the outbox. Approval must be recorded before the wait for the news fails in A2.
  A model for part two and a loopback PostgreSQL; no GitHub, no cluster

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp ANTHROPIC_BASE_URL=<model gateway> \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] [APPROVED_VERSION_NEWS_MODEL=<model>] \
  [APPROVED_VERSION_NEWS_MODEL_KEY_FILE=<file>] [APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE=<gateway audience>] \
  [APPROVED_VERSION_NEWS_STEP=a4|off|answers] [APPROVED_VERSION_NEWS_ARM=head|base] [APPROVED_VERSION_NEWS_RUNS=<n>] \
  bash scripts/e2e/approved-version-news.sh [--part one|both] [--control]
# → "approved version news e2e: PASS in <n>s (assertions: <counted>/<expected>; part two: a4 head 3/3 (head only: the base arm passed 10 of 10 at 578c6abb, main meets R4 since #4203); off head 3/3, base <p>/<n> (…); answers head 3/3 (head only: the base arm passed 10 of 10 at 578c6abb, the daemon's news task states the rule in both arms); model calls: <n>)", exit 0
```

The proof checks approval of both design documents, the owner's start, and delivery of approved changes to the responsible worker.
It is one script in two parts.
Part one is a driver with no agent, and proves what the daemon sends.
Part two is real Oh My Pi sessions, and proves what the prompts make an agent do with a new version, which no driver can stand in for.
A run of both parts is the default and the `c-live` command.
A run that sets `APPROVED_VERSION_NEWS_STEP`, `APPROVED_VERSION_NEWS_ARM` or `APPROVED_VERSION_NEWS_RUNS` is a measurement, not `c-live`, and its last line reads `MEASURED`, never `PASS` (part two, below).
`--part one` runs part one alone, and its last line says that part two did not run (`approved version news e2e: PASS in <n>s (assertions: <counted>/<expected>; part one alone, part two did not run)`).

It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without them), `tar`, `awk`, `bun` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no GitHub, no deployed Dispatch.
`LEGION_TEST_PG_DSN` is required and names a PostgreSQL on this machine:
the drivers create their databases there, Dispatch's and one for each daemon run, and drop them on exit.
The DSN's role must be allowed to create and drop databases.
The server must offer the `pgvector` extension that Dispatch's migrations create.
The `arguments` check refuses a DSN that is unset or whose host is not loopback with exit 2, before anything is built or extracted.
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
A measured run of part one in a Legion worker pod took 146 s, 74 s of it the driver and most of the rest building the driver and Dispatch.
A measured run of both parts took 2774 s.
Part two's eighteen runs took 103 s to 178 s each, 2645 s in all, and made 248 model calls.
The negative control took 276 s, and two minutes of that was the bounded wait that its failure ends.
The run around each driver is [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s four checks.
The script makes that run in a subshell of its own, so that it can read the run's outcome and the driver's output.
The script prints the last line itself, through [`lib/run-verdict.sh`](./lib/run-verdict.md#librun-verdictsh).
That line reads PASS, the control's verdict or `MEASURED` only for a run that reached one of the script's two ends, each of which calls `run_end`: the exit of a run of part one alone, or the script's last statement.
A run a signal ended reads `FAIL at <check>`, naming the check it stopped in, since bash runs the exit trap with status 0 then, and keeps the signal's status;
an `exit 0` before either end reads FAIL and exits 1.
A refusal inside the lib, exit 2, is the script's exit 2 too.

| check | what it holds |
| :--- | :--- |
| `arguments` | `--part` is `one` or `both`. `--control` runs part one only. PostgreSQL must be on a loopback address. Part two needs a model key, the pinned Oh My Pi, and the parent of the pinned prompt commit. |
| `gateway-token` | when part two runs on the pod's identity token: the metadata server minted a JWT for the audience whose `exp` claim leaves it more than 40 minutes (`gateway_keep_seconds`), written to a key file of the run's own scratch under `TMPDIR`, mode 600, which is removed on any exit; a first mint that fails fails the run with exit 1, before anything is built; the check starts the refresher, which mints the next token when the one in the file has 40 minutes left and tries again 30 s after a mint that fails, until the script's exit stops it (`mint_gateway_token`, `refresh_gateway_token`); [`lib/approved-version-news-runs.test.ts`](../lib/approved-version-news-runs.test.ts) drives the script's run of both parts over a stand-in `curl` that answers the metadata server with JWTs whose `exp` claim it sets, beside a run on a key file and a run with neither a key nor an audience |
| `plan` | when part two runs, before part one: part two's driver, built from this checkout with `-tags e2e` (`build_daemon_driver`), the one build both parts then run, prints its plan under `-part-two-plan` and makes no run, with no `LEGION_TEST_PG_DSN`, so it makes no database (`driver_plan`): a `plan step <word> <name> <arm>…` line for each step, in order, and `plan runs <n>`; it is read once with no pick, the plan of a full run, and, for a run that picks, once more with the run's pick; a pick the driver refuses (`plan refused: …`, a value that names no step, no arm or no count) is refused with exit 2, in the driver's words; a driver that prints no plan, or a plan of no step, a step of no arm or of an arm other than `head` and `base`, or no count, fails the run; `head_only` holds the measurement that retired each base arm, which the driver does not know, and the plan of a full run must agree with it (`check_plan`): a step the plan makes in the head arm alone that `head_only` holds no measurement for, a step it makes in both arms that `head_only` holds one for, and an entry of `head_only` for a step the plan does not make each fail the run, naming the step |
| `prerequisites`, `broker`, `driver`, `proof` | [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh) builds and runs the current daemon and Dispatch. Both parts share one driver build. |
| `assertions` | each step prints `ok` and the number of `assert` lines in `part_one_checks`; the script reports the total before reading the run's status |
| `control` | Approval is recorded but the outbox cannot deliver its news to the reviewer. The script accepts only A2's missing queued task after all five setup checks. A build, setup or unrelated failure is not a successful control. |
| `key-leak` | once part two ran: nothing of the model key occurs in the evidence directory, counted with `grep` reading what it looks for from a pipe or a file, so only the count is printed: a key file's first 8 characters, or, for a key file's key that is a JWT, its header, the part before its first dot (`key_leaks`, [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s), or, for the identity token, the header of each token the run minted, which names the key Google signed it with and opens every token signed with that key, since a JWT's first 8 characters are those of every JWT whose header names its algorithm first; a key file it can no longer read, or that holds nothing, fails the check, naming the file |
| `part-two` | passed by a run of part one alone, which says part two did not run; otherwise, for each step the driver's plan of this run makes and each arm it makes that step in, `<step> <arm>: <p> of <n> runs that reached the assertion passed`, counted from the driver's `run <step> <arm> <n>: PASS` and `FAIL:` lines against the plan's count of runs, with each `SETUP:` or `HARNESS:` run named and not counted; every head run reached its assertion and passed, and a head run that did not fails the check, which names that run's line; the base arm bites for a step where a base run failed at its assertion, and a base arm that passed every run that reached its assertion is `no control` for that step, which the last line says and which fails nothing, as is a step whose base arm the pick leaves out; `a4` and `answers`, which a run that picks no arm makes in the head arm alone, each read `<word> head <p>/<n> (head only: …)` with the measurement that retired its base arm (its entry of `head_only`, `head_only_why`); a setup failure never makes the control bite; a run that sets any of the three variables that pick part two's runs reads `MEASURED` in place of PASS, and its part of the last line opens `a partial run picked by <each variable it set>`, then names each step and arm of a full run's plan the pick leaves out and its count of runs of each arm where it is not a full run's (`pick_said`) (`part_two_step`, `check_plan` and `part_two_deadline`, which [`lib/approved-version-news-verdicts.test.ts`](../lib/approved-version-news-verdicts.test.ts) runs over driver output and plans of each kind, a full run's `a4` and `answers` and a pick of one arm among them; [`lib/approved-version-news-runs.test.ts`](../lib/approved-version-news-runs.test.ts) drives the script's run of both parts over stand-ins, a full run, picks of `ARM=base`, `STEP=a4` and `RUNS=1`, a pick whose head run fails, and plans that add a step, give `a4` its base arm back or refuse the pick) |

## Part one

Nothing of the approval path is stood in for.
The driver builds `packages/envoy`'s `cmd/dispatch` and runs it on a database of its own.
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
Mid-run fixtures hold the prior work start and the versions their workers took. Initial approval
is written by the person through Dispatch. A1 begins with no prior start and drives the owner's
`handoff_complete` with a design report over the daemon's route. Other completions and moves back
also use the daemon's routes with the grants of the sessions that call them.
Every check that holds prints `   assert <step>: …`, which the script counts, and the first that does not prints `FAIL <step>: …`;
a failure outside the checks, such as the harness's read of a daemon that died, prints `FAIL <step>: the step stopped on the failure the test log above names`, in words of no check;
every wait is bounded and its failure names what it waited for and what it last saw;
and every check that nothing arrives watches a window, from the act it is about until three seconds past a delivery of the same run, in which that delivery arrived.

| Step | What the driver checks |
| :--- | :--- |
| `a2-the-reviewer-is-told-the-changed-sections` | The reviewer receives the approved change after its open turn ends. Its task names `Design`, not `Summary`, and versions 1 and 2. The issue moves back only when the reviewer asks it to. A second tree receives no such task. |
| `a1-approval-opens-the-completed-design` | The owner completes the design. It stays closed until the person approves the request for the spec and Verification. A later Verification draft does not close it. |
| `a3-a-checks-change-reaches-accepting-and-implementing` | Checks-only approvals reach the root architect in accepting and the implementer in implementing. A carry from an answered question sends no news of a design change. |
| `a5-the-tester-passes-and-the-reviewer-is-told` | The reviewer receives approved check changes after the tester passes. A child's reviewer receives no news of a check that does not apply to the child. |
| `a6-a-merged-root-is-told-nothing` | The merged root does not receive a change task and cannot move back. |
| `a7-the-merger-starts-with-a-draft` | Both mergers receive work before anyone approves one root's newer Verification draft. |
| `r6-only-the-root-is-told-of-its-checks` | An approved change to the root's checks reaches the root's holder and architect, not the children's workers. |
| `off-the-daemon-sends-nothing` | The earlier work start opens the design without approval. A later approval sends no change task; a separate review starts in the same window. |

What part one stands in for lies outside the approval path:
the broker is a native `nats-server`;
GitHub is a REST stand-in of the driver's own, `versionNewsGitHub` (each repository with default branch `main`, as the package's `repositoriesGitHub` answers it; the ref of `main`, which each launch of a role reads before its repository role file; the pull request of each member seeded in `testing` or `reviewing` open at its head, a full commit ID, on a base tip of its own, which the launch of a reviewer reads its base from; every other request answered 404);
the Apps' tokens are placeholders; Envoy's listener is the package's `noticeListener`;
and no agent runs: each claim is launched by the package's fake runtime, which provisions its own workspace.

## Negative control

`--control` holds the design-news outbox for the first reviewer's issue while allowing the person
to approve and the daemon to record the approval. Only the timeout waiting for the reviewer's
queued task counts as a failure that exercises the assertion. Part two uses the parent of the
pinned prompt commit as its separate comparison.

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
The daemon's own notices go to the package's `noticeListener`, so a session hears the daemon only as a task on its worker stream, and what it hears over Envoy is another session's message.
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

Each step runs three times in the head arm and then three times in the base arm, each run on trees of its own and bounded at eight minutes, but for `a4` and `answers`, which a run that picks no arm makes in the head arm alone.
Their base arms are retired: each passed 10 of its 10 runs at the merge base, main 578c6abb, and its head arm 3 of 3, so no control can separate the arms there.
Each has a reason of its own.
`a4` drives R4 through the child's own architect, which main's #4203 gives every started child, and the base commit's own prompts tell that architect to tell its workers of a version once its parent approves it, which is R4 (measured at 26392323: dispatch://INFRA-175/artifact/a4-base10-2639232-txt and dispatch://INFRA-175/artifact/a4-head3-2639232-txt).
The rule `answers` tests, that a holder whose work a new version makes stale moves back with a reason naming the version and the change and one whose work it leaves current writes a comment naming the version and why, is written in the daemon's own news task (`holderRule`, `internal/workflow/design_news.go`), and both arms run the head's daemon, so the base's role prompts need not carry it (measured at e5081eb2: dispatch://INFRA-175/artifact/answers-base10-e5081eb-txt and dispatch://INFRA-175/artifact/answers-head3-e5081eb-txt).
The last line says so in each one's place, `a4 head 3/3 (head only: the base arm passed 10 of 10 at 578c6abb, main meets R4 since #4203)` and `answers head 3/3 (head only: the base arm passed 10 of 10 at 578c6abb, the daemon's news task states the rule in both arms)`, from the script's one list of those measurements, `head_only`.
The steps, the arms each runs in and the count of runs are the driver's step table's alone (`sessionsSteps` and `pickSessions`, in `internal/daemon/approved_version_news_transcript_test.go`).
The driver prints them as its plan before its first run, and under `-part-two-plan` prints the plan and makes no run, which the script's `plan` check reads before part one: the script keeps no copy of the table.
A measurement is the one fact the driver does not know, so the `plan` check fails the run, naming the step, where the table and `head_only` disagree.
`off` is the one step whose control can bite at its base, where its base arm passed 0 of 3 runs.
The command below that measures a base arm ten times repeats either measurement.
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
So one command measures the `a4` base arm ten times, as the measurement that retired it did, and `APPROVED_VERSION_NEWS_STEP=answers` measures `answers`':

```sh
APPROVED_VERSION_NEWS_STEP=a4 APPROVED_VERSION_NEWS_ARM=base APPROVED_VERSION_NEWS_RUNS=10 \
  LEGION_OMP_PATH=/opt/omp/bin/omp ANTHROPIC_BASE_URL=<model gateway> LEGION_TEST_PG_DSN=<dsn> \
  bash scripts/e2e/approved-version-news.sh
# → "approved version news e2e: MEASURED in <n>s (assertions: 52/52; part two: a partial run picked by APPROVED_VERSION_NEWS_STEP=a4 APPROVED_VERSION_NEWS_ARM=base APPROVED_VERSION_NEWS_RUNS=10, leaving out a4 head, off head, off base, answers head, with 10 runs of each arm in place of 3: a4 base <p>/<n> (…); model calls: <n>, evidence: <dir>)", exit 0
```

The news task of the answers step carries its own closing rule (`holderRule`, `internal/workflow/design_news.go`).
That rule tells the worker to move back when its work is stale and to comment when it is current.
So the base arm passes that step as often as the head, which is why its control is retired.

`APPROVED_VERSION_NEWS_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the script's transcript and, in a `part-one.*` and a `part-two.*` directory of their own, the lib's transcript, the `nats-server`'s log, the daemon's own (`daemon.log`), Dispatch's (`dispatch.log`) and the driver's output (`proof.log`), and for part two `natsd.log`, `listener.log`, each pane's own output (`panes/`) and each run's session transcripts (`transcripts/`).
