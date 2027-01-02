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

Part one is a driver with no agent, against the real Dispatch server this checkout builds, its events on a `nats-server` of the run's own, and the whole daemon `legion start` boots, over a PostgreSQL the caller names:
the news of an approved spec version waits behind a reviewer's open turn, then names the changed section and both versions, and the issue stays in reviewing until the reviewer's `request_backward_move`;
one request names both documents, a root under `root-issues` gates `criteria` beside `spec`, one approval opens both rows, and a new Verification version closes one;
a checks-only version reaches the architect holding an accepting root, an implementing root's implementer, the reviewer a tester's pass starts, the merger a closed gate held back, and, in a tree with children, the root's holder alone;
an answered ask block, a merged root and a daemon under `gates.design: off` send nothing, each in a window a delivery of the same run arrives in.

It is one script in two parts.
Part one is a driver with no agent, and proves what the daemon sends.
Part two is real Oh My Pi sessions, and proves what the prompts make an agent do with a new version, which no driver can stand in for.
A run of both parts is the default and the `c-live` command.
A run that sets `APPROVED_VERSION_NEWS_STEP`, `APPROVED_VERSION_NEWS_ARM` or `APPROVED_VERSION_NEWS_RUNS` is a measurement, not `c-live`, and its last line reads `MEASURED`, never `PASS`.
`--part one` runs part one alone, and its last line says that part two did not run (`approved version news e2e: PASS in <n>s (assertions: <counted>/<expected>; part one alone, part two did not run)`).

Where the schema holds the told record (`design_news_told`), each member seeded in a phase with work takes a holder row that the driver writes by hand: version 1 of each document whose step the driver records for its tree.
The start path cannot write that row here: its raise of an entry writes the row from the tree's gate as it stands, and each gate's step is recorded and opened in its own step, after the boot.

A2 runs first, and each gate's step is recorded and opened in its own step: the driver records the step itself, applying the daemon's `GateRegistered` fact as part two's setup does, and the person approves.
The negative control must fail at a delivery of A2, before any other step runs.

Each role is brought to ready over the daemon's worker stream as its pane's shim brings it, answering the negotiation and the state probes, working each prompt as one turn, and opening a turn of its own where a step needs one running;
it calls the daemon's routes with grants minted for its registered session: `handoff_complete` and `request_backward_move`.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `a2-the-reviewer-is-told-the-changed-sections` | two roots in `reviewing`, each gating its spec alone: each architect's approval request, the driver's record of the spec's step at version 1 and the person's approval; then the first root's architect's version 2, changing `## Design`, the reviewer's own turn, and the person's approval of version 2; once the task is seen queued, the turn's end; then the reviewer's `request_backward_move` to `implementing` | each gate open at version 1, the first closed at version 2, the reviewer in its turn, and the gate open again at the approval (these five hold on a daemon from before the change too); then a task queued on the reviewer's claim behind its turn, with its connection sent nothing for three seconds; once the turn ends, that same delivery sent, naming `"Design"` and versions 1 and 2, and not `"Summary"`; the issue still `reviewing` three seconds on, then `implementing` after the move; the second root's reviewer and architect sent nothing in that window |
| `a1-one-request-opens-both-rows` | a root in `admitted` with a Verification document: its architect's one approval request with `include_verification`, the driver's record of the `criteria` step and then of the `spec` step, the person's one approval of the spec, then version 2 of the Verification document | the ask names both documents at version 1; `GET /legion/v1/state`'s `gatedSteps` both recorded and `waiting`, then both `approved`, with the root released into `planning`; then `criteria` waiting at version 2 with version 1 approved, `spec` still approved |
| `a3-a-checks-change-reaches-accepting-and-implementing` | a root in `accepting` and a root in `implementing`, each gating both documents, the second's spec holding an open ask block: the person's answer to that block, which Dispatch writes as version 2 and approves by carrying the approval before it; in that window version 2 of the first root's Verification document, changing its check, approved; then the same of the second root's | the second root's `spec` row open at version 2; the root architect, which holds the first root in `accepting`, sent a task naming the changed check and versions 1 and 2, at the entry the start path gave it, the root still `accepting` three seconds on; the second root's implementer and architect sent nothing in that window; then that implementer sent a task naming its changed check and versions 1 and 2, and no spec section |
| `a5-the-tester-passes-and-the-reviewer-is-told` | a root in `testing` with no child, gating both documents: the root tester's own turn; version 2 of the root's Verification document, approved; in that turn, the tester's `test` handoff written on Dispatch's handoff route and its completion with a pass; then the turn's end; then a second tree, a root at `admitted` with a child in `testing`, gating both documents, version 2 of that root's Verification document, approved, and the child's tester's handoff and pass (a root in `testing` with an open child would wait in `awaiting_children`) | the news queued behind the turn; the completion 200 and the root in `reviewing`; the reviewer the pass launches, brought to ready, sent a start task naming the changed check and versions 1 and 2; the tester, whose phase ended before its task could go, sent nothing in that window; the second tree's gate open at version 1; the child in `reviewing`, and its reviewer's start task naming no check and no change, the version having changed nothing the child holds |
| `a6-a-merged-root-is-told-nothing` | a root in `merging` with its child in `reviewing`, gating its spec alone: GitHub's close of the root's pull request as merged, a `notifications.github.…pr.<n>` envelope as Envoy relays the webhook; then version 2 of the spec, approved; then the merger's `request_backward_move` to `implementing` | the merge recorded and the root in `verifying`, its close waiting for the child; the child's reviewer sent a task naming `"Design"` and versions 1 and 2; the merger sent nothing in that window; the move refused `BACKWARD_REFUSED`, since no role runs `verifying` and a merged change never moves back, the root still `verifying` |
| `a7-the-merger-waits-then-reads-the-opening` | two roots in `retro` gating both documents: version 2 of the first one's Verification document, which closes its gate; both implementers' completions of retro; then the person's approval of version 2 | both in `merging`; the second's merger launched, and in that window the first's merger not launched; after the approval the first's merger launched, brought to ready and sent a start task holding its own text, a blank line, and then `The design gate of <root> opened`, naming the changed check and versions 1 and 2 |
| `r6-only-the-root-is-told-of-its-checks` | a root in `retro` with a child in `implementing` and a child in `testing`, gating both documents (a root in `implementing` with an open child would wait in `awaiting_children`): version 2 of the root's Verification document, approved | the root's implementer sent a task naming the changed check and versions 1 and 2, and the root's architect a summary naming the same, each at the entry the start path gave it; neither child's worker sent any task in that window |
| `off-the-daemon-sends-nothing` | the second daemon, under `gates.design: off`, with a project of its own and `acme/gadgets` on each tree's root: the driver records each of two trees' spec steps, the first tree's root in `retro` with a child in `reviewing`; version 2 of the first tree's spec, approved; the second tree's tester writes its `test` handoff and passes | each gate approved at version 1 when the driver records it, with no person asked; the approval's `artifact.approved` event in the daemon's `processed_events`; the reviewer the pass launches sent its task; the first tree's architect, implementer and child reviewer sent nothing in that window |

The base is `e3152081a4c3`, the commit before the change this proof measures: the first parent of `news_change`, #3995's squash commit `b537812fb53d`, which the script names by its full hash (`news_base`).
The base is a fixed commit rather than the merge base with `origin/main`: the merge base of a branch merged forward past `news_change` holds that change, and part one's control passes there, so the merge base is no control.
The driver compiles there, and A2 needs only the `spec` step, which a daemon from before the change records too.

## `automatic-upgrade-kind.sh`

It builds the driver with cgo, since the test binary's SQL check parses statements with PostgreSQL's parser; the driver runs in the worker image, so that image's C library must be as new as the host's.

|step|what it holds|
|:---|:---|
|`no-controller-took-a-turn`|the project's controller sent no model request and the cluster lists no controller pod; a request without a system prompt, as Oh My Pi's thinking probe sends, is no role's turn|

The script gives the driver container a route to the pods' addresses through the kind node and allows the Docker client 30 seconds to finish that command.

It runs on an amd64 (x86_64) Linux host with `docker`, `go`, `git`, `openssl`, `jq`, `kubectl`, `curl`, `zstd`, a tar with `--zstd`, `awk`, `sha256sum`, `sha512sum` and `python3`.

## `check-states-publish.sh`

The driver, `check-states-publish.ts`, acts as one session with the agent token (each write naming the session as `actor`) and as the person `alice` through `GET /auth/_dev/signin`.
It subscribes to `notifications.dispatch.issue.ACME.ACME-1.>`, which holds the subject the daemon's durable consumes (`notifications.dispatch.issue.>`), keeps every event it reads there, and parses the payload of every `check.state_changed` event with `CheckStateChangedEventPayloadSchema` of `packages/contracts`.

## `check-states.sh`

The project and its issues are made through Dispatch's routes, and the daemon's record of each issue is seeded on its open pull request, with its spec's design gate opened: in testing, or, for the tester pane's issue, admitted, so that the daemon starts the tester from the issue's task plan.
A case may also file issues while it runs, without the label `legion`; the driver is then the team of their tasks.
The project's default repository is the first selected case's.
The driver first names every selected case's repository as the default once, because Dispatch reads a repository's GitHub id then, and otherwise only in a later pass.
A case reads each state as Dispatch's outbox publishes it on `notifications.dispatch.issue.<project>.<key>.…` and Dispatch's `check_states`.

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

### The `ci-results-from-record` group

It reads each state as Dispatch's outbox publishes it on `notifications.dispatch.issue.<project>.<key>.…`, each settlement as the listener publishes it on `notifications.github.acme.widgets.pr.<n>.checks`, Dispatch's `check_states`, the CI record's bucket, and the cutoff of each CI repair pass in Dispatch's log.

## `claude-backend-tmux.sh`

The rig is scratch Postgres, NATS, Envoy listener and native Dispatch from `lib/rig.sh`, the workflow's vocabulary from `lib/workflow.sh`, the transcript checks from `lib/claude-transcript.sh` over the transcript's file on the devbox, `admission_cap: 1`, and the design gate off, so planning starts with no approval.

`prerequisites` still asks once whether a Docker daemon answers (`choose_rig_backend`), only so that `refuse_leftovers` lists the containers an earlier run may have left.

## `composed-workflows.sh`

The available cases are `readers`, `child-wait-defaults`, `needs`, `unplanned-takeover`, `handover`, `subset`, `outside-verified-close`, `outside-backlog`, `launch-identity`, `review-pass-first`, `review-pass-merge-only`, `review-pass-ci-ok`, `review-pass-ci-ok-after-merge`, `nested-join`, `pod-plan-to-close` and `upgrade`.

`pod-plan-to-close` runs one issue from its owner plan to the daemon's close on a pod runtime that keeps the sandbox runtime's launcher-slot rules.
A planner, an implementer, a reviewer, the generated merger and the generated production tester each report at once, and no claim may start while its earlier process runs.
Each pod refuses each start it lacks the slot of once, and that start runs in the next pod within 10 seconds, while the orphan sweep keeps its production interval of one minute.

## `daemon-dispatch-skew.sh`

`--out <dir>` keeps the logs in a new or empty directory: `go-test.json`, `go-test.stderr.log`, `go-test.exit` and `verdict.tsv` for a local run (`test-binary.json`, `test-binary.stderr.log`, `test-binary.exit` and `verdict.tsv` in the prebuilt form), and the files of `daemon-go-job.sh` for a Job.

### A local run

It starts its own PostgreSQL from the pinned pgvector-textsearch image through [`skew-postgres`](docs/skew-postgres.md), a Go program that starts the container with Testcontainers: 2 CPUs, 2 GiB of memory, its data directory on tmpfs and a 1 GiB `/dev/shm`, as the overview gives every scratch Postgres.
`SKEW_POSTGRES` names the program, and the script refuses, with exit status 2, a value that is not the absolute path of an executable file.
Without `SKEW_POSTGRES`, the script builds the program with `go build` in the `packages/envoy` of the checkout that holds the script, within 600 s.
It runs the image by the local tag that `SKEW_PG_TAG` names, or by its digest when `SKEW_PG_TAG` is unset, and passes the digest as `--pin`.

Docker then records `MemorySwap` as twice the memory limit, 4294967296, where its daemon supports swap limits, so the server can use up to 2 GiB of swap on a host with swap; a Docker without swap limit support records -1.
The server's password is 32 hexadecimal digits that the script generates and writes to an env file, `postgres.env`, under `umask 077`, which it gives `skew-postgres` with `--env-file`.
`skew-postgres` gives the password to Docker in the body of its create request.

So no command line holds the password, where another user of the machine could read it in `/proc`.

The script replaces that password with `[redacted]` in go test's JSON events, in go test's standard error and in the `psql` diagnostic of a server it cannot reach;
`skew-postgres` redacts the database log it prints when the server does not accept connections within 300 s.
Each call to `skew-postgres` and to `psql` has a deadline, through `timeout --foreground`, so the signal that the launcher sends to its process group still reaches the call:
30 s for `docker context inspect` and each `psql` query,
600 s for `skew-postgres start`, which checks the started container's limits before it returns, after up to 120 s for the start and 300 s for readiness,
and 90 s for `skew-postgres remove` at exit.

A start that exits other than 0 fails the run by name with exit status 3; `skew-postgres` has then removed the container itself, and the script still calls `remove`.
The start prints one `id=<64 hexadecimal digits>` line and one `address=<IP address>` line, and any other output fails the run by name with exit status 3.
The script sets `TESTCONTAINERS_RYUK_DISABLED=true` for both calls, whatever its caller's environment holds, so Testcontainers starts no reaper container.
It passes `--evidence`, which is the arm's `SKEW_ARM_EVIDENCE` or else `postgres` in the log directory, and `--private`, which is the arm's `SKEW_ARM_PRIVATE` or else `postgres-private` in its scratch directory.

The script exports the endpoint it checked as `DOCKER_HOST`, and `skew-postgres` starts and removes the container only on that Docker: it refuses before any create or removal when Testcontainers would use another ([`skew-postgres.md`](docs/skew-postgres.md#command-line)).

The WAL position covers every database of the server, so it also counts the writes of a test database that the test dropped before it ended.

A reading of the wrong form shows in its reason on one line, with the password replaced by `[redacted]` and then cut to 80 characters.
The script does not judge these readings itself:
the pass arm of the Bazel test requires a positive count ([the launcher's pass decision](docs/daemon-dispatch-skew-live.md#the-pass-decision)).
The container is named `$DAEMON_DISPATCH_SKEW_PG_PREFIX-<random>`, the script passes the prefix as `--prefix`, and the default prefix is `daemon-dispatch-skew-<8 hexadecimal digits>`, new for each run, so two runs on one Docker do not see each other's container under their prefix.

When `CC` names a `zig-cc.sh`, as it does under a Bazel target with the `cc` tool, the script writes a `cc/zig-cc` in its scratch directory that sets `LEGION_ZIG` to the Zig binary and runs that `zig-cc.sh`, and gives go test that program as `CC`.
The daemon test binary's `TestMain` runs `fixtureenv.Guard` (`packages/daemon/internal/fixtureenv/fixtureenv.go`), which unsets each `LEGION_` variable that is not `LEGION_TEST_*`, `LEGION_E2E*` or on its keep list, `LEGION_ZIG` among them.
Without the program, `testbuild`'s own `go build` in the test process compiles `runtime/cgo` with a `zig-cc.sh` that cannot find its Zig binary.

### The prebuilt form

`--test-binary <file>` and `--prebuilt-envoy <directory>` go together, in a local run only; `--job` refuses them.
`<file>` is the daemon's test binary, as `go test -c -race ./internal/daemon` builds it, and `<directory>` holds an executable `dispatch`, as the pinned `testbuild` package takes it from `LEGION_E2E_PREBUILT_ENVOY`.
The script makes the same worktrees, the same Postgres and the same WAL readings as above, and compiles no test: it builds only `skew-postgres`, and only when `SKEW_POSTGRES` is unset, which the Bazel target sets.
In the daemon worktree's `packages/daemon/internal/daemon`, with `LEGION_TEST_BUILD_BAZEL` unset, it runs `go tool test2json -t -p github.com/sjawhar/legion/daemon/internal/daemon` in command mode over a `bash -c` wrapper that runs the binary with `-test.v=test2json -test.paniconexit0 -test.timeout=<60 × count>m -test.count=<count> -test.run <pattern>` and writes the binary's exact exit status to `test-binary.exit` in the `--out` directory.
The binary's environment is that of go test above, with `GOROOT/bin` first on `PATH`, `PWD` the package directory, `LEGION_E2E_PREBUILT_ENVOY=<directory>`, `GOPROXY=off`, `GOTOOLCHAIN=local` and `GOFLAGS=-mod=readonly`.
In command mode the converter marks the package `fail` when the process fails, also after a framed `PASS`, as `go test -json` does.
The script reads the status back from that file, writes `UNKNOWN` there in its place when the wrapper wrote no whole number, and prints `test binary exited <status>; go tool test2json exited <n>`.
`--test2json <file>` goes with `--test-binary`: the script then runs `<file>`, an executable build of the SDK's `cmd/test2json`, in place of `go tool test2json`, and the line ends `test2json exited <n>`.
The SDK ships no prebuilt test2json, so `go tool test2json` builds one into the go command's build cache before it runs it.
The converter exits 1 for any failed child, so the script requires it to exit 0 exactly when the status is 0, and exits 3 otherwise.
The verdict takes the status that the wrapper wrote to `test-binary.exit`, never the converter's.
This is the test binary's result under test2json, not a go test verdict.

`--prebuilt-trees <directory>` goes with `--test-binary` and `--prebuilt-envoy`.
`<directory>` holds a directory `<commit>` for the daemon commit and for the Dispatch commit, each a checkout of that commit without its `.git` file, as [`make-daemon-dispatch-skew-repo.sh`](docs/make-daemon-dispatch-skew-repo.md) writes it; the script refuses a directory that lacks either.
The script makes no worktree and writes nothing into either checkout: it runs the test binary in the daemon checkout and gives the Dispatch checkout as `LEGION_E2E_REPO_ROOT`, each in place, so each checkout can be read-only.
To find each checkout, the script takes the first regular file that `git ls-tree -r` lists for the commit, resolves that file under `<directory>/<commit>` with `realpath`, and requires its `git hash-object` to be the commit's blob.
The directory that holds the resolved file is the checkout, so a checkout that is a link, or a tree of links to each file as a Bazel sandbox gives it, runs from the directory that holds the files.
Then the script compares the checkout with its commit at each path where the daemon commit and the Dispatch commit differ, as `git diff-tree` lists them, with the `git status` comparison that the check of the `.sum` files below makes: the checkout must hold each such file of its commit with the commit's contents, and no such file that its commit lacks.
So the checkout of the other commit fails, also when the two commits share their first file, as the two pinned commits do.
A first file that cannot be read or is not its commit's, or a difference at one of those paths, makes the script exit 3 before it starts Oh My Pi or a container.
The script compares no other file of the checkout: the build action that wrote it checks each commit out from that commit's tree and counts its files and links ([`make-daemon-dispatch-skew-repo.sh`](docs/make-daemon-dispatch-skew-repo.md)), and these checks only tell the two checkouts apart and find their files.
The check of the `.sum` files below reads each commit's tree into a scratch index with `git read-tree`, and compares the checkout with that index alone, with `core.fileMode=false`: the check compares the contents of each `.sum` file, not its mode, since a Bazel output is mode 0555.
It drops the column of `git status` that compares the index with `HEAD`, since the scratch repository's `HEAD` names no commit of either tree.

### The Bazel test

`//scripts/skew-live:daemon_dispatch_skew_live_test` and `//scripts/skew-live:daemon_dispatch_skew_live_failure_test` are small tests tagged `requires-docker`, each with a short timeout and a deadline of 60 s, which main's full run runs with the rest of `//...`.
Each runs this script once against a PostgreSQL in the isolated test Docker, with the daemon commit `a8d1243215896292303a83ca01ebe3213e20485f` and the Dispatch commit `05cdb479489f0cb6fca2362c549173e3d85161d2`:
the first with one named database test, which must pass, and the second with a selector that matches no test, which the script must reject.
The two commits are the build targets `//scripts/skew-live:daemon-pack` and `//scripts/skew-live:dispatch-pack`, which fetch each commit by its ID from GitHub, and `//scripts/skew-live:skew-repo` checks each out into a directory for `--prebuilt-trees`.
The launcher records the memory and CPU limits of its container's cgroup with no verdict.

- [`daemon-dispatch-skew-live.sh`](docs/daemon-dispatch-skew-live.md), the target's launcher, which checks the two prebuilt binaries against their build records, runs the arm that `SKEW_LIVE_ARM` names, checks what the arm leaves behind and keeps the evidence.

- [`daemon-dispatch-skew-build.sh`](docs/daemon-dispatch-skew-build.md), which builds one pack's binary, the daemon's test binary or Dispatch, offline in a `SkewGoBuild` action and writes its build record.

- [`skew-postgres`](docs/skew-postgres.md), the Go program that starts the script's Postgres through Testcontainers, checks its limits, reads the server without `docker exec`, and takes the final evidence before it removes the container.

- [`fetch-daemon-dispatch-skew-pack.sh`](docs/fetch-daemon-dispatch-skew-pack.md), which fetches one pinned commit and the Go modules it pins.

- [`import-daemon-dispatch-skew-pack.sh`](docs/import-daemon-dispatch-skew-pack.md), which checks such a pack and imports its commit into a scratch repository.

- [`make-daemon-dispatch-skew-repo.sh`](docs/make-daemon-dispatch-skew-repo.md), which imports both packs and checks out each commit in a build action.

- [`daemon-dispatch-skew-event.jq`](docs/daemon-dispatch-skew-event.md), which selects the named test's passing event from the test binary's events under test2json.

- [`daemon-dispatch-skew-pack-module-files.sh`](docs/daemon-dispatch-skew-pack-module-files.md), which takes the module files of a pack's commit, from which the fetch script downloads the Go modules that the commit pins.

- [`daemon-dispatch-skew-go-failures.sh`](docs/daemon-dispatch-skew-go-failures.md), which writes each arm's record of failed tests, builds and packages.

### Output and exit status

In a local run, once go test has ended, the script writes go test's own exit status, a whole number and a newline, to `go-test.exit` in `--out`, before its verdict, and prints `go test exited <n>` for people;
a program that judges the run reads the file, since the log also holds whatever the tests printed.
In the prebuilt form the file is `test-binary.exit`, with the test binary's own exit status or `UNKNOWN`, and the line is `test binary exited <status>; go tool test2json exited <n>`, or `test2json exited <n>` with `--test2json`.
In a local run, after go test, the script lists each `.sum` file that go test changed or added in either tree, with `git status --untracked-files=all --ignored=matching`, so neither the repository's settings nor a `.gitignore` hides one.
In a workspace, go adds the sum of a module that no `go.sum` or `go.work.sum` of the build pins to `go.work.sum`, even with `-mod=readonly`, so such a file means a build read a module that its own commit does not pin, and no verdict on the tests holds.
The script then prints `daemon-dispatch-skew: go test changed these sums files, so a build read a module that its own commit does not pin:` and each file as `<daemon|dispatch>: <status> <path>`, and exits 3 with `SKEW FAIL (exit 3)`, not the exit 1 of a run whose tests failed.
`//scripts:daemon_dispatch_skew_test` runs it with a fake go that adds `go.work.sum` to the Dispatch worktree, once hidden by `status.showUntrackedFiles=no` and once by `.git/info/exclude`.

It exits 2 on invalid input, and 3 when it reports a setup or log-collection failure, a `.sum` file that go test changed, or a Job skip verdict.

At exit, also after a failure or a signal, it removes the container by its name with `skew-postgres remove`, then each worktree that it made, by its exact path; in the prebuilt form it made none, and it removes no checkout of `--prebuilt-trees`.

### Step times

When a step ends, the script prints `daemon-dispatch-skew: step <label> <UTC time to the millisecond>`, or `UNKNOWN (date exited <n>)` in place of a time that `date` cannot give.
The labels, in order, are `local-start`, once the arguments are checked;
`worktrees-start` and `worktrees-done`, around the two worktrees, or in the prebuilt form around the check of the two checkouts;
`omp-done`, once Oh My Pi is found or downloaded;
`pg-started`, once `skew-postgres start` has returned;
`wal-before-done`, after the connection check and the first WAL reading;
`tests-done`, once the tests have ended;
`cleanup-start` and `cleanup-done`, around the cleanup at exit, before its last `SKEW FAIL (exit <n>)` line;
and inside the cleanup, `pg-removed`, once `skew-postgres remove` has returned, when the run started a container, and `worktrees-removed`, once the worktrees that git lists are removed, when it lists any.
The prebuilt form makes no worktree, so it prints no `worktrees-removed`.
A run in a build Job, and a run that refuses its arguments, prints only `cleanup-start` and `cleanup-done`.
[The launcher](docs/daemon-dispatch-skew-live.md#step-times) passes each of these lines on to its test log and its `timing.txt` as the script prints it.
`//scripts:daemon_dispatch_skew_test` checks that a passing group run prints the eleven lines in that order, with times in order, and that the prebuilt form with `--prebuilt-trees` prints the ten lines without `worktrees-removed`.

### Selector regression fixture

It checks exact group selection, current-ref refusals, a remote `DOCKER_HOST`, that `skew-postgres` gets the current Docker context's endpoint as `DOCKER_HOST` for the start and the removal when none is set, explicit regex selection and missing, skipped, failed and incomplete results.
It checks that `go-test.exit` holds go test's exit status: 0 for a passing run and for a run with no test, 1 for a go that exits 1 after passing test events, and 1 for a go that prints the text line `go test exited 0` and then exits 1 with no event.
It runs `failure_arm_rejected` of [`daemon-dispatch-skew-live-go.sh`](docs/daemon-dispatch-skew-live.md#the-pass-decision) on the files of three runs whose selector matches no test: it accepts the run in which go reported no test and exited 0, and refuses the go that printed `go test exited 0` and exited 1, and a go whose one test skipped, whose package output printed `SUMMARY UNKNOWN: no test reported a result` and `SKEW FAIL`, and which exited 0.
It runs the prebuilt form with a stand-in test binary that writes test2json's framing and its own environment, under the real `go tool test2json`.
For a binary whose named test passes, it checks `SKEW PASS`, a `test-binary.exit` of 0, the line `test binary exited 0; go tool test2json exited 0`, the verdict row, the daemon package directory, the prebuilt Dispatch, no `LEGION_TEST_BUILD_BAZEL`, `GOPROXY=off`, and the `-test.` flags with the selector.
For a binary that matches no test, it checks `SUMMARY UNKNOWN`, `SKEW FAIL`, a `test-binary.exit` of 0, and that `failure_arm_rejected` with the name `test-binary` accepts the run.
For a binary that prints a passing test and `PASS` and then exits 7, it checks a `test-binary.exit` of 7, the line `test binary exited 7; go tool test2json exited 1`, `SKEW FAIL`, a package `fail` event, a `FAILED package` line from the failure recorder, and a refusal that names `the test binary exited 7, not 0`.
As a control, a copy of the script that takes the status from the converter writes 1 for that binary, not 7.
It also checks that `--job` refuses the prebuilt form and that `--test-binary` needs `--prebuilt-envoy`.
With `--prebuilt-trees`, it runs the prebuilt form on two checkouts of the fixture's two commits, each with a file that the commit lacks, made read-only as Bazel makes its outputs.
A binary whose named test passes gets `SKEW PASS`, runs in the package directory of the daemon checkout, and finds the file of the Dispatch checkout in `LEGION_E2E_REPO_ROOT`; the script runs no `git worktree` and no `tar`, and both checkouts keep their names, modes and contents.
With a tree of links to each file of the two checkouts, the binary runs in the directory that holds the files.
In a repository whose `HEAD` names no commit, as the launcher's scratch repository, the passing binary still gets `SKEW PASS` and the script names no `.sum` file; as a control, a copy that keeps the lines of `git status` that compare the index with `HEAD` fails it with exit status 3 and names the `go.sum` of both checkouts.
A binary that changes the tracked `packages/envoy/go.sum` of a writable Dispatch checkout fails with exit status 3, and the script names that file alone as `dispatch:  M packages/envoy/go.sum`, and so does a Dispatch checkout whose `go.sum` differs from its commit.
As controls, the passing binary fails with exit status 3 under a copy of the script that reads no tree into the scratch index, which names the Dispatch `go.sum` as untracked;
under a copy without `core.fileMode=false`, which names the read-only Dispatch `go.sum` as changed;
and under a copy whose cleanup takes the two checkouts for worktrees, which names each as a path where git lists no worktree.
A daemon checkout that holds the Dispatch commit's files fails with exit status 3 and names the file that is not the daemon commit's, and a Dispatch checkout that cannot be read fails with exit status 3 and stays in place; neither runs the test binary.
The test also checks that `--prebuilt-trees` needs `--test-binary`, that a path that is no directory is refused, and that a directory that lacks the Dispatch commit's checkout is refused before any external command.
With `--test2json` naming a wrapper that records its arguments and runs the build of `//bazel/go:test2json`, the passing binary gets `SKEW PASS`, the line `test binary exited 0; test2json exited 0` and its verdict row, and the wrapper records `-t -p github.com/sjawhar/legion/daemon/internal/daemon`;
the binary that exits 7 gets a `test-binary.exit` of 7 and the line `test binary exited 7; test2json exited 1`.
`--test2json` without `--test-binary`, and a path that is no executable file, are refused before any external command.
A stand-in `skew-postgres` records its arguments and environment.
The test requires the pinned image by its digest, or the local tag of `SKEW_PG_TAG` with the digest as `--pin`, a container name under the prefix, exactly the six server settings with `max_connections=1039`, the env file `postgres.env` with mode 0600 and the one key `POSTGRES_PASSWORD`, the evidence and private directories, and `TESTCONTAINERS_RYUK_DISABLED=true` for the start and the removal although the caller set `false`.
A copy of the script that starts its Postgres with `max_connections=100` fails the check of the server settings.
It checks that a relative `SKEW_POSTGRES` is refused before any external command, and that without `SKEW_POSTGRES` the script builds the program in `packages/envoy` and runs the program it built.

It checks that `psql` gets the password through `PGPASSWORD`, that the four test database URLs carry it, and that two runs use different passwords.

The test checks the order `psql`, `psql`, go, `psql`, both readings and the byte count, and the lines for a count of 0, a reading that fails, a reading that is no LSN, a reading after go test that fails, one that is not an LSN and a byte count, and a reading before and one after go test that hold the password, which the lines show as `[redacted]`.
A successful reply that begins with `UNKNOWN` and holds the password is data too: before and after go test, the lines show it as not an LSN, with the password as `[redacted]`.
A stand-in `timeout` records each deadline, so the test checks the bound of each `skew-postgres` and `psql` call and that every one of them runs under `timeout --foreground -k`.
With each call made to hang in turn, `skew-postgres start`, `psql`, `docker context inspect` and `skew-postgres remove`, the stand-in shortens the bound to 1 s, and each hung call fails the run by name.
A start that fails its checks and a start that prints no address fail the run by name, and the container is still removed;
a removal that fails makes the run exit 3 with `SKEW FAIL (exit 3)`.

In the mode `term-burst`, the stand-in `skew-postgres start` starts a process that, once the script has reaped the call's `timeout`, sends 200 TERMs to the script alone;
the run must exit 143 and end with `SKEW FAIL (exit 143)`, and the cleanup must remove the container, both worktrees and the scratch files.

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

### Sealed Bazel route

The bounded Docker runner gives Docker and pinned Compose commands what is left of the proof's budget.

### Manual VM route

The proof requires a successful, complete Docker server-version reply containing a non-whitespace character before it checks Compose, starts the stack or builds the image.
The bounded Docker runner gives the image build 20 minutes and other Docker and Compose commands 30 seconds each.

If Docker does not confirm removal of the Compose project or Envoy image, the proof names the unconfirmed resource and finishes the other cleanup.
The proof keeps an earlier failure status.
If it had succeeded, it exits with the failed Docker removal's status.
The evidence directory retains the stack and image-build logs, renders, Compose startup and teardown logs, the image removal log, each start's health and process-setting records, and the connection and refusal evidence.

### Focused safety checks

The preflight label also checks that a whitespace-only Docker server version prevents the manual entry from checking Compose or starting setup.

## `dispatch-delivery-intents.ts`

Each target sets `DELIVERY_INTENTS_E2E_CASE` to its case and hands the run the seven programs of `//packages/envoy:delivery_intents_binaries` in `DELIVERY_INTENTS_E2E_BINARIES`, the driver's bundle (`//scripts:delivery_intents_driver_bundle`, the driver with the `nats` client built in) in `DELIVERY_INTENTS_E2E_DRIVER`, a PostgreSQL server of its own (the `postgres` service, which sets `LEGION_TEST_PG_DSN`) and Bun.
So the run builds nothing and unpacks no dependency install, and each program writes its log in the test's undeclared outputs while the run goes, so a target killed at its deadline keeps the lines written until then.

- `LEGION_TEST_PG_DSN` — required

  a scratch PostgreSQL server with `pgvector` available and `pg_textsearch` in `shared_preload_libraries`, on `127.0.0.1`, `localhost` or `::1`: `lib/loopback-dsn.py` asks libpq which host the DSN names, and the run refuses every other answer.
  The run creates two databases of its own there, Dispatch's and the broker's, and attempts to drop both on exit.
  Shell create/drop reads this variable by name through `lib/delivery-intents-db.py`.
  The driver uses the same helper to read `DATABASE_URL` from the private `dispatch-env.json`.
  The helper validates the loopback address with the existing libpq parser and gives the unchanged connection string directly to libpq, so passwords and TLS key passphrases retain their quoting and never reach a process's arguments.
  SQL or connection failures exit nonzero; result rows use `|` between fields, a newline between rows, and empty text for NULL.
  The preflight and each SQL connection refuse every `service` parameter, including an empty value or an encoded parameter name.
  Preflight and connection failures print fixed categories without DSN-derived values; SQL failures print safe operation context and SQLSTATE.

- `DELIVERY_INTENTS_E2E_BINARIES` — unset, which builds every program from this checkout

  a directory holding `listener`, `natsd`, `fixturebuckets`, `dispatch`, `dev-oidc-issuer`, `broker` and `role-service`, the names `//packages/envoy:delivery_intents_binaries` gives them:
  the run takes those and builds nothing, and refuses `--build-from` beside it.
  A relative path is read under `TEST_SRCDIR`, as a Bazel target's `$(rlocationpath)` names it

- `DELIVERY_INTENTS_E2E_EVIDENCE_DIR` — `TEST_UNDECLARED_OUTPUTS_DIR` under `bazel test`, else unset

  when set, each program writes its log in this directory while the run goes, the Dispatch server's as `dispatch.log`, so a run stopped before its cleanup keeps the lines written until then; the run fails before its cases if it cannot write there

The NATS server stands behind the auth callout that the secrets broker (`cmd/cipherd`) answers: a listener takes a send that the role service passes on only there.
The issuer writes a token of an account of its own for each of the two listeners, Dispatch and the role service, and the broker gives each the rights that a deployment has.
`fixturebuckets` and the driver, which are none of those programs, share one static user that natsd admits by itself (`-callout-static-seed`).
`fixturebuckets` also makes the role service's stores (`-role-stores`), with a record that leaves every role to the listeners, so the role service passes each send on to the listener.
It makes what the listener's endpoints for Dispatch read, too (`-dispatch-endpoints`).
A second listener serves them in every case, under the machine id that it shares with Dispatch, and no session registers at it: the broker lets only the listener beside Dispatch serve them.
The role service (`cmd/role-service`) is the driver's, as the server is, and only the cases at `DISPATCH_ROLE_DELIVERY=service` start it.
The server itself is the driver's: `dispatch-delivery-intents.ts` starts it with the environment the script wrote for it and nothing else, `SIGKILL`s it where a case asks for that, and starts it again on the keeper's socket, which is the same port every time.

The two sessions, `dintents-a` and `dintents-b`, register through `POST /v1/interests/subscribe` asking for their own consumers, and the driver stands in for both:
it answers each relay frame on `notifications.envoy.deliver.<session>` `received` and then `done`, as a plugin does, answers the send route's connection probe, and counts the copies each consumer was handed.
`dintents-a` claims the role `dintents-role` through `POST /v1/roles/set`.
The person every write names is `delivery-intents`, through the trusted header (`DISPATCH_IDENTITY=header:X-Dispatch-User`), and the issue is `DIN-1`.

Each item below names a case and how it is driven, then what each session's consumer must have been handed for the case to pass.

- `mention-session` — the person comments on `DIN-1` mentioning `session:dintents-a`

  one copy for `dintents-a`, none for `dintents-b`

- `mention-session-killed` — the same, with the server `SIGKILL`ed the moment its answer arrives and started again

  one copy for `dintents-a`, none for `dintents-b`:
  the intent its write committed is relayed by the process that follows it, exactly once

- `mention-role` — the person comments mentioning `role:dintents-role`, which `dintents-a` holds

  one copy for `dintents-a`, none for `dintents-b`

- `mention-role-moved` — the same, with the run holding the outbox's publisher hold `dispatch-outbox` from before the write until after the move, the server `SIGKILL`ed on its answer, the claim moved to `dintents-b` while it is down, and the server started again

  one copy for `dintents-b`, none for `dintents-a`:
  the role's holder at delivery is handed the comment, and the holder at the write is handed nothing.
  The hold is what makes that certain rather than likely:
  the write wakes the first process's outbox at its commit, and that outbox would resolve the role and send while the write's answer was still in flight.
  The case takes the hold through the SQL helper and waits for the server to report `outbox_publisher` false (`/healthz`) before it writes, so the only relay of the intent is the restarted server's, after the claim has moved

- `message-direct` — the person sends a direct message to `dintents-a` (`POST /api/v2/agents/{session_id}/comments`)

  one copy for `dintents-a`, none for `dintents-b`, and the attempt settles `sent`: the create answers that, or `pending` once it has waited one second for the relay, and the message then reads `sent`

- `message-direct-during-registration` — the driver leaves a direct message pending, adds a live row to `server_processes` whose signing keys no server of the run holds, restarts Dispatch with `DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_PROCESS_HEARTBEAT=2s` (a live window of three heartbeats, 6 s, and a wait of 8 s after the first refusal), keeps that row's heartbeat fresh until the server logs `a live server process refuses this one's signing keys`, then sets it 4 s old, so it lapses about 2 s later inside that wait, and sends a second direct message to the retained listening socket while the server waits at admission

  no publisher hold and no send before admission: the refusal line comes first (a server that reaches admission without waiting there fails the case); no `dispatch-outbox` row stands in `duty_holds` when the server starts, the log holds no `dispatch outbox: took the publisher hold` line before `dispatch: registered this server process` (one queue writes both lines, in the order the server logged them), and neither a `dispatch-outbox` row nor a copy of the pending message is there before the server's own row stands in `server_processes`; after the registration the hold's row and its line appear, the second create's attempt settles `sent`, and `dintents-a` gets one copy of each message, `dintents-b` none.
  The server is held where its outbox already stands built, so the case does not rest on which boot step takes the registry lock first.
  The case judges what it read inside the window before the create's answer:
  a hold taken there fails it with `the outbox took the publisher hold before registration` (`… took the publisher hold and tried to send before registration` when the message from before the restart also arrived), and an early copy alone with `the outbox tried to send before registration`

- `message-direct-killed` — the person sends a direct message to `dintents-a`; the driver kills and restarts the server after the create answers

  one copy for `dintents-a`:
  the copy the killed process relayed is not sent a second time

- `broadcast` — the person broadcasts to both sessions (`POST /api/v2/broadcasts`)

  one copy each

- `broadcast-killed` — the same, with the server `SIGKILL`ed on its answer and started again

  one copy each

- `order-burst` — the person sends 10 direct messages to `dintents-a`, each once the one before it has answered

  each message stored once in `dintents-a`'s stream, in the order they were written:
  each one's `Envoy-Stream-Seq` is higher than the one before it

- `order-burst-killed` — 10 direct messages to `dintents-a` with the run holding the outbox's publisher hold while the person writes, each sent once the one before it has committed its delivery intent (read in `delivery_intents`) rather than once it has answered, and the server `SIGKILL`ed on the last answer and started again

  every create answers `pending`, and, as in `order-burst`, the stream holds each message once, in the order they were written:
  the next process relays the whole burst, its intent pass and its event batches side by side

- `rolled-back` — the server is restarted with `DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_DELIVERY_COMMIT=rollback`, which fails every delivery write inside its own transaction, and the person's comment is written there; the server is then restarted with no hook

  no copy for either session, the write answered the hook's 500, `delivery_intents` holds the rows it held before it, and the rolled-back write left no comment of its own and no delivery attempt.
  The rows are read for the same reason `killed-before-the-commit` reads them, below

- `killed-before-the-commit` — the server is restarted with `DISPATCH_TEST_HOOKS=1 DISPATCH_TEST_DELIVERY_COMMIT=hold`, which holds every delivery write inside its transaction and logs `test hold: delivery write held before commit`; the comment is written, the server is `SIGKILL`ed the moment it logs that line, and it is started again with no hook

  no copy for either session, `delivery_intents` holds the rows it held before it, and the killed write left no comment of its own and no delivery attempt:
  a kill between a write's delivery intents and its commit leaves nothing at all.
  The rows are read because the copies alone would not see a comment and an attempt that did commit without their intents: nothing of this build sends such an attempt until the relay's adoption takes it, a claim lease after the write

Every case above runs with `DISPATCH_ROLE_DELIVERY=listener`, the default.
The five below run with `DISPATCH_ROLE_DELIVERY=service`, where Dispatch sends to a role through the role service, and with `DISPATCH_SESSION_DELIVERY=listener`, the default.
Dispatch's NATS user may itself publish to a session and to a role, so no copy says who sent it.
So each of the five also reads the role service's own count, `envoy_role_service_sends_total` for `caller_kind="dispatch"`: it must equal the number of Dispatch's messages to a role that the stream stored since the case began, and a send that went around the service makes the two differ.

- `mention-role-service` and `mention-role-moved-service` — as `mention-role` and `mention-role-moved`

  the same copies

- `role-held` — `dintents-a` holds the role and the role service is stopped; the person comments mentioning the role, sends a message to it, and comments on an issue that is routed to it; after 10 seconds the driver starts the role service

  no copy in those 10 seconds, for either session or in the stream, though the waiting event's `attempt_count` shows that the outbox tried it; then one copy of each for `dintents-a`, as Dispatch's, one of each in the stream, and Dispatch takes the reply of `dintents-a` to the comment

- `role-unheld` — the person comments mentioning `role:dintents-unheld`, which nobody holds, and comments twice on an issue that is routed to it; then `dintents-a` claims it

  the stream keeps each on the role's lane, `notifications.envoy.kept.role.dintents-unheld`; after the claim, one copy of each for `dintents-a`, the two events in their order

- `controller-feed` — the driver writes an event of the controller feed of the project into the database, since nothing writes one yet, while nobody holds `legion-din-controller`; it moves the event's next try an hour away, and `dintents-a` claims the role

  nothing in the stream before the claim; after it, one copy for `dintents-a` within 30 seconds

The three below run with `DISPATCH_SESSION_DELIVERY=envoy` as well, where Dispatch reaches sessions through NATS alone.
Dispatch's `ENVOY_URL` is then a proxy of the driver's.
It passes on the read of who holds a role, and refuses and records every other request.
Each of the three fails where the proxy recorded one, and where a message of Dispatch's lies on `notifications.agent.`, the subject of the listener's send route.
They send nothing to a role, so the role service does not run.

- `native-running` — `dintents-running` follows an issue; the person sends it a direct message, mentions it on `DIN-1`, and comments on the issue that it follows

  one copy of each for `dintents-running`, none for `dintents-b`, and the message reads `sent`

- `native-stopped` — `dintents-stopped` registers and ends; the person sends it a direct message, and it registers again

  the message reads `queued`; then one copy for `dintents-stopped`, none for `dintents-b`

- `native-private` — the person makes an issue in a private project and mentions `dintents-member` and `dintents-outside` in one comment on it; the token of the first session names the project, and that of the second does not

  one copy for `dintents-member`, none for `dintents-outside`

  The driver issues both tokens itself and serves the listener the route that says what a token holds ([`lib/scoped-sessions.ts`](lib/scoped-sessions.ts)), since the run's broker has no sign-in for a person

A case that expects a copy waits up to 30 s for it and 4 s more, in which a second copy of the same write would show;
one that expects none waits until the restarted server reports that it holds the outbox's publisher hold (`/healthz`'s `outbox_publisher`), whose first intent pass runs at once, and listens 4 s more.

The work directory, under `TMPDIR`, holds the binaries and, with no evidence directory, the logs of natsd, fixturebuckets, the issuer, the broker, the two listeners, the role service and every server the driver started.

Failed runs retain diagnostic logs, but cleanup removes the binaries, NATS data, `dispatch-env.json`, the keys of the callout and the identity tokens that the run made.

Cleanup stops every process the run started, including the server and the role service that the driver owns, and attempts to drop the run's databases.
If a database cannot be dropped, cleanup warns; that warning alone does not change the run's exit status.

## `dispatch-github-verified.sh`

- `c-snippet`

  `go-store`, `go test -tags testhooks -count=1 -v -timeout 300s -run 'GitHub|Refresh|Link|Migration|^TestTheCheckRowsAgreeWithTheirGoCode$|^TestEveryPredicateCheckAgreesWithItsGoCode$' ./internal/dispatch/store/ ./internal/dispatch/store/integration/` (a serving commit without `store/integration` gets `./internal/dispatch/store/` alone);
  `go-github`, `go test -tags testhooks -count=1 -v ./internal/dispatch/githubapp/ ./internal/dispatch/github/`, both packages whole;
  `go-api-github`, `go test -tags testhooks -count=1 -v -run GitHub ./internal/dispatch/api/tests/checks/ ./internal/dispatch/api/tests/delivery/ ./internal/dispatch/api/tests/github/ ./internal/dispatch/api/tests/issues/ ./internal/dispatch/api/tests/closes/ ./internal/dispatch/api/tests/issuestate/ ./internal/dispatch/api/tests/legion/ ./internal/dispatch/api/tests/workflow/ ./internal/dispatch/api/tests/rest/ ./internal/dispatch/api/tests/requests/ ./internal/dispatch/api/tests/routes/`;
  `go-api-read-class`, `go test -tags testhooks -count=1 -v -run 'EveryRead|ReadClass' ./internal/dispatch/api/tests/asks/ ./internal/dispatch/api/tests/checks/ ./internal/dispatch/api/tests/conversations/ ./internal/dispatch/api/tests/artifacts/ ./internal/dispatch/api/tests/issuelists/ ./internal/dispatch/api/tests/issues/ ./internal/dispatch/api/tests/projects/ ./internal/dispatch/api/tests/rest/ ./internal/dispatch/api/tests/requests/ ./internal/dispatch/api/tests/routes/`;
  `ui-list` and `ui`, `e2e/github-line-snippets.e2e.ts` under the verified profile;
  `cache-list` and `cache`, `e2e/github-snippet-cache.multiprocess.e2e.ts` under the cache profile

- `c-github-account`

  `go-store` and `go-github`, as above;
  `go-githuboauth`, `go test -tags testhooks -count=1 -v ./internal/dispatch/githuboauth/`;
  `go-routes`, `go test -tags testhooks -count=1 -v -run 'GitHubLink|BrowserPrincipal' ./internal/dispatch/routes/`;
  `go-cmd-dispatch`, `go test -tags testhooks -count=1 -v -run 'Settings|README|GitHub' -skip '^TestLegionReaderReadsNoGitHubOrCIRowOfAPrivateProjectsRepository$' ./cmd/dispatch/`, which skips the one test it matches that needs ClickHouse, since the driver starts none;
  `account-list` and `account`, `e2e/github-account-link.multiprocess.e2e.ts` under the verified profile, whose identity rows also run against the signed-IAP pair `DISPATCH_E2E_IAP_SERVER_BIN` names

- `c-snippet-lifetimes`

  `go-github`, as above, with its exact-boundary deadline tests;
  `cache-list` and `cache`, whose lifetime rows run under both API versions

## `dispatch-record-events/run.sh`

| Mode | Builds | What it proves | The build that fails it |
| --- | --- | --- | --- |
| `core` | the head | One record per write that sets a field, none for a resend or a plan at or below the held version; its payload is the route's answer, and for a step the steps read's record plus `changed` but for `plan_document`, which the steps read fills from the plan in force and the event carries as null; a step's record is published once, on the record family alone, and a plan's once there and once as `workflow.task.dependency_changed` on the issue's own subject; no issue event list holds it, and `GET /api/v2/events` lists it with `issue_key` null; the issue's `last_seq` and `updated_at` do not move, alice's dot stays off, and four fenced writes sent at the sequence read before a step write answer 200; the record family alone rebuilds each run as the steps read gives it; a change of role holders still lights the dot | the branch before the record family, which publishes records on the issue subjects and moves `last_seq`; a build whose fence counts every event, which answers the fenced writes 409 |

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

The process tests reuse these cases with isolated `storetest` databases, `startDispatchProcessWith`, `testwait` and an absolute age threshold of 10000.
There case d's server waits 5 seconds for its lock (`freezetest.Harness.LockWait`, which sets `DISPATCH_TEST_HNSW_FREEZE_LOCK_TIMEOUT`); the process test refuses a wait of zero or less for it, which would leave its server production's 30 seconds to wait out.
Every other process case, case c in case d's own target among them, starts its server with no such setting and so refuses, through the run line's `lock_timeout`, a server that would give a deployment any wait but 30 seconds; `hnswfreeze.TestTheFreezesLockTimeoutIsThirtySecondsUnlessATestShortensIt` holds the same 30 seconds for the worker on its own.

## `hnsw-freeze-seed.sh`

- `search_items_queue` is empty, and so is `search_coverage_deltas` while `search_upkeep_kept_triggers_stand()` answers true.
  Once the database has switched to search upkeep it answers false and no server folds `search_coverage_deltas`, so a row left there is no debt.

- `meaningwork.Settled` returns true, recorded as `meaning_vector_graphs`: every project has its `meaning_vectors` partition, except one that is private or whose privacy preparation stands, which has none; and the meaning vector fill is paused, or it is done and every graph of every partition is valid, ready and live.

- `/healthz` answers 200; each Warm tick reads it once and records its nullable commit as `health_commit`.

After the high control stops gracefully and passes its unchanged-frozen-XID check, the low-threshold head (`seed-low`) starts and rechecks every Warm probe after restart as well.

- All seven reference queues are empty: `refs_forms_owed`, `refs_decisions_forms_owed`, `refs_decisions_forms_seed_owed`, `refs_store_forms_owed`, `refs_result_forms_owed`, `refs_one_source_owed` and `refs_one_source_seed_owed`.

## `issue-create-receiver.sh`

The v1-only patch moves the ordinary create refusal into the v1 handler and leaves the outage check in the common handler.
The actual CLI posts external creates to v2, so under this mutation its creates succeed as the direct v2 creates do, and their assertions fail too.
The actual command chain is `packages/envoy-client/bin/dispatch.ts` → `runDispatchCli` in `src/dispatch-cli.ts` → `executeDispatchTool` in `src/dispatch-execute.ts` → the issue command handler in `src/dispatch-commands/issues.ts` → `DispatchClient.issue` in `src/dispatch-http.ts` → `POST /api/v2/issues`.

## `leading-mark-reads.sh`

- `leading-mark-reads.sh`

  a running Dispatch reads a stored text that starts with a byte order mark, U+FEFF, as the browser's Markdown parser does, driven over HTTP through the real `envoy-dispatch` built from this checkout and started by the browser suite's harness (`packages/dispatch/e2e/harness-up.ts`), on a database of its own for each of its three parts in a loopback PostgreSQL the caller names:
  one leading U+FEFF is dropped before the first line and a second one is text;
  every position the server answers beside a rendering, and every search snippet, points into the text as stored;
  and no read changes the stored bytes or the version count.
  A throwaway change to the checkout that breaks one of these fails the part that reads it, which is the negative control

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/leading-mark-reads.sh
# → "leading mark reads e2e: PASS in <n>s (evidence: <directory>)", exit 0
```

**Negative control.**
Each control applies one throwaway change to the checkout and runs the same command:

- the version read stores this build's rendering of a version when it differs from the stored bytes (`api/core/requestkit/artifacts.go`): `reads` fails at `stored bytes of … unchanged by the reads`

- `pmdoc`'s `markdownOffsets.inMarkdown` and `offsetsBack` in `display_places.go` drop the mark without moving the offsets past it: `reads` fails at a range or snippet assertion

- `searchSnippet` reads its cut without `pieceSpelled`: `snippets` fails

## `left-session-claims.sh`

The rig is the person-handover proofs' (`internal/daemon/person_handover_scratch_dispatch_test.go`), with `newPersonHandoverRigOn` at the script's broker and checkout:
the real Dispatch server `packages/envoy` builds, with the agent token the daemon's `dispatch_token_file` carries, the trusted identity header a person's act goes through, its events on the broker and a database of its own;
and the daemon in the driver's process, booted through `run` with `dispatch_url` at that server, reading those events, on a database of its own, with a cap of three and the design gate off, so a root's tree opens with no approval and starts its planning.
Dispatch judges a session's claim by that session's record in the Envoy registry, which it reads from the listener by id, and refuses to judge one whose listener does not answer (`ClaimBlockedBy` and `FetchHolderLiveness` in `packages/envoy/internal/dispatch/api/issues/issuekit/issue_claim.go`).

| step | driven by | read back as |
| :--- | :--- | :--- |
| `a-fresh-session-releases-the-left-session` | a session creates a root with the `legion` label, the person sets it todo, the daemon admits it and launches its architect, which comes up as session S1, and the root plans; S1 claims the root with `dispatch claim`; S1's registration on the listener ends; the controller's `fresh_session` on the root's architect; the daemon launches it again and it comes up as session S2, which claims nothing | the claim records S2; Dispatch's events of the root hold an `issue.released` whose actor is the daemon's own session `legion-daemon:<PROJECT>` and whose previous claim is S1's (`released`), waited for two minutes at most; `dispatch read --issue <root>` prints `Claimed by: nobody` (`claimed-by-nobody`) |

## `lib/dispatch-thread-pages.ts`

The production check of an issue's thread pages, `order=activity` on `GET /api/v1/issues/{key}/comments` and `/asks`, and of a reply's quote: Verification's `c-production` runs it once production serves the merge.
An issue's posts are among its comments, so no list of messages is read.

The walk reads, on each `--walk` issue, every page of `comments?order=activity&person=in`, `comments?order=activity&person=none` and `asks?order=activity&thread=1`, following each `before` until it is null.
It requires the walk to hold the threads that R2 and R4 select from the issue's lists read with no `order` (the ask list with `thread=1`), in their order, each with the `last_activity_at` R2 gives it: the newest `created_at` of its entries, and for an ask also the `at` of the answer and of the resolution it holds now, in UTC and cut to microseconds.
It requires each page's `remaining` to be the number of threads the walk reads after that page, and 0 exactly on the page whose `before` is null.
On the comment pages, a thread is on the page of `person=in` where a person (an author of the kind `user`) wrote in it, where one of its comments names a person, where a person's Inbox holds its first comment, where its first comment has an anchor, or where a reply in it shows `reply_block.quote`, and every other thread is on the page of `person=none`.
A reply to a reply is in no thread on these pages, and the probe groups the lists the same way, so such a reply counts for neither page.
A reply to a block of a post since deleted shows no `quote`, since every answer leaves it out (R8) while the page reads the stored one.
The lists do not show whom a comment names or whose Inbox holds a thread.
The server keeps a name at the write, from the person links (`dispatch://person/`) of the text and from the `person:` targets of `mentions`, keeps no name of a person the writer may not name, and keeps the name after an edit or a delete takes its link away.
A person's Inbox holds a thread's first comment where a comment of the thread named that person, or where that person put a check-in on the thread.
So where such a reply, whose `reply_block.deleted_at` is set, or a comment whose text holds a person link, is all that could put a thread on the page of `person=in`, the probe accepts the thread on either page, and counts such threads as `either_way` on the lines of both pages.
A thread that the lists tie to no person can still be on the page of `person=in`, for a name or an Inbox that the lists do not show: the probe accepts it there, and counts such threads as `unseen_person` on the line of `person=in`.
A thread that the lists tie to a person must be on the page of `person=in`, and every thread but the daemon's below must be on exactly one of the two comment pages.
A thread whose first comment was a message (`moved`) that a session wrote, or is an agent's note for the issue's people (`note`), is on the page of `person=in`, unless that message went to an agent.
A thread whose root the issue's daemon wrote, `legion-daemon:` and the issue's project key, and whose first comment has no anchor is on neither page.

The weigh reads, on each `--weigh` issue, All's first pages, `comments?order=activity&person=in` and `asks?order=activity&thread=1`, with `Dispatch-Trees: 1`.
It requires each to hold `threads`, `before` and `remaining` and no other member, and each row to equal the row R2 builds for its thread from the lists read with the same header, but for `last_activity_at`.
It prints each page's bytes, and their total against R7's 630,000 bytes as a measurement that fails nothing (`over_bound`), beside the bytes of `GET /api/v1/issues/{key}` and `GET /api/v1/issues/{key}/events?order=desc&limit=200` read with the same header.

The timing makes the four first-page reads of R7 that remain, each with `Dispatch-Trees: 1`: All's two, and Mine's two with `author=` a person's login.
It times a fifth read beside them, Agents' `comments?order=activity&person=none`, against the same bound.
The comment reads are of the `--time-comments` issue and the ask reads of the `--time-asks` issue.
Mine's login is the person with the most entries on that issue's list of the route, or, where no person wrote on that one, on its other list, that a person wrote on, the smaller login at a tie;
an issue no person wrote on fails the step.
An ask's entries are R2's: the ask, each comment whose `ask_id` names it, and the answer and the resolution it holds now.
Each read makes 5 warm-up reads and 30 timed ones, and the step fails where the nearest-rank 90th percentile of the time to the first byte is above 200 ms.
That time includes the network from where the probe runs, so it is more than the time at the server.

The quote step writes on `--issue`, as the bearer's session (`--session <id>`, `thread-pages-check-<uuid>` by default), a comment whose one block holds the word `quokka` twice.
It replies to that block with `quote` `quokka` and `occurrence` 1, and requires both values back in `reply_block` from `GET /api/v1/comments/{id}` of the reply.
The two comments stay on the issue, so name a scratch one.

A step fails where a read answers other than `200`, or `201` for a write, where a page read answers the bare list or no page, where a walk leaves out, adds, reorders or misdates a thread, where a comment thread that the lists select is on both comment pages or on neither, and where a page's `remaining` is not the number of threads after it.
It fails too where a page holds another member or a row the lists do not give, where no try's lists agree, where a timed read's percentile is above 200 ms, and where a reply's read-back holds no `quote` or another one.

## `lib/github-apps.sh`

`require_app_inputs` also fills `app_key_unsets`, the `env` argument list (`-u NAME` …) every proof passes to a process it starts, so no such process inherits an App credential, the proof human's included.
It strips the implement App's two profile names, the one the input names and its read profile, when that role is read — the review App has no broker secret — and the implement default's two;
`LEGION_REVIEW_APP`, the broker secret that released the review App's tokens before its key replaced them;
`GH_REVIEW_APP_PRIVATE_KEY_B64`, the variable an older recipe's `private_key_command` read that key out of;
`LEGION_E2E_REVIEW_APP_KEY_COMMAND`, which this lib alone reads and whose value may be a key itself, since the refusals above turn back the common pastes but a value that holds a key and still runs — a one-line `printf` of a PEM — is taken, and no process a run starts needs it;
and every exported variable whose name holds `PRIVATE_KEY`.
`require_app_inputs` builds that list with `app_credential_unsets [SECRET...]`, which strips each broker secret it is given and its read profile (`SECRET_READ`) before the names above: a rig whose two role Apps are both broker secrets, as `single-node-acceptance.sh`'s are on its broker route, calls it with both and reads no other input of this lib.
On its proxy route that script calls it with the implement App's secret alone, sets `github_apps_read` to `implement` itself and writes its block with `write_github_apps --proxy`.

## `lib/hnsw-freeze.sh`

`dispatch-freeze-test` also starts each server with `DISPATCH_TEST_HOOKS=1`: seed mode's main build can be an older one, which turns its test hooks on only with that setting, and a build of the current code ignores it.

Each Warm tick reads the real `/healthz` response once for its status and its nullable commit, recorded as `health_commit`.
After the high control stops gracefully and its unchanged-frozen-XID control passes, the low process starts and runs every Warm probe again.

- `no-lock-timeout` makes the freeze's lock timeout value zero, so its VACUUM waits for the lock without limit; case d must reject it, because no `lock_not_taken` line arrives inside the window the case allows for its server's wait.

## `lib/install-key-file-model-route.sh`

Before it writes the profile, the installer runs `<key-dir>/anthropic-key --preflight`, the file the profile runs, and refuses unless it prints a key.
A `--key-dir` where that file cannot run, on a `noexec` mount for example, is refused there and not at a pane's first model call.

## `lib/kind-sandbox.sh`

- `kind_sandbox_await_image NODE IMAGE`

  waits until the CRI of `NODE` resolves `IMAGE`, which the caller imported or tagged in the node's containerd: the CRI learns of it from containerd's events, a moment after `ctr` returns.
  It asks up to 30 times, with a second between two tries, and returns 1 when the last one fails

Each Docker, kind, kubectl and curl command of the functions above runs under `kind_sandbox_deadline`, directly or through `kind_k_within`, `kind_sandbox_capture` or `kind_k_capture`, with these limits in seconds, and each has the 10-second KILL grace after its limit:

- `kind_sandbox_await_image`: 10 for each `crictl inspecti`.

## `lib/leftovers.sh`

It lists containers only where the run chose Docker (`rig_backend`, set by `choose_rig_backend`).
On the host route the daemon was unavailable to the probe, so the rig does not claim the container listing was read.
A failed or incomplete listing refuses with status 2 rather than counting as empty.
A listed container whose inspect fails also refuses unless the client exited normally with status 1, delivered all output, and reported that the container no longer exists.

## `lib/live-daemon-proof.sh`

The drivers share their Go harness the same way:
`internal/daemon/live_proof_test.go` (no build tag, so the package's ordinary `go test` builds it too) holds the broker and log variables (`LEGION_E2E_NATS_URL`, `LEGION_E2E_DAEMON_LOG`);
the configuration the daemon boots with (`newLiveProof` reads `LEGION_E2E_NATS_URL`, skips when it is unset, and builds the workflow configuration around it);
the stream the daemon's intake consumes;
the Dispatch board stand-in (`liveDispatch`, in `internal/daemon/dispatch_board_test.go` beside it, which holds each issue's status, parent and labels and 404s an issue it does not hold), which the drivers of `handoff-records.sh`, `late-completion.sh`, `plan-guidance.sh`, `plan-task-size.sh`, `owner-steps-client.sh`, `role-holders-real-sessions.sh`, `task-copies.sh`, `issue-branch-after-merge.sh` and `approved-version-news.sh` replace with the real Dispatch server;
the store; the seeding of a tree into the next free admission slots (`admit`);
and the envelope, `processed_events` and notice reads and writes a step makes, the notices read by the issue whose architect they tell (`architectNotices`), and GitHub's merge of a pull request (`publishMergeOf`).

## `lib/proofs.bzl`

`//bazel/sh:harness.sh` runs the script from a copy of the target's runfiles under `TEST_TMPDIR`.
A script that names that copy as `LEGION_E2E_REPO_ROOT` (`task-copies.sh`) names the test's own tree, which testbuild takes beside the declared commands; it refuses any other checkout.

A proof that uses the checkout's Dispatch CLI (`cli = True`) takes its script's arguments in `args`.
Its `part`, as each part of `owner-steps-client.sh` has, is the script's first argument, before `args`.

## `lib/rig-services.sh`

- `rig_service_wait`, 300: the seconds `start_docker_postgres`'s container and `single-node-acceptance.sh`'s compose project are given to serve, since a loaded docker daemon takes minutes to start one.
  Each `docker run` that starts one ends at this bound.

- `rig_docker_wait`, 30: the seconds any other call to the Docker daemon may take, so a daemon that stops answering ends the call, not the run.

- `rig_build_wait`, 3600: the seconds `docker build` of an image may take, since a cold build from source runs far longer than a call the daemon answers at once.

- `rig_docker [--within SECONDS] ARG...` is every Docker call of the rigs, the container starts included.
  It runs `docker ARG...` only where the run chose Docker (`rig_backend`); otherwise it runs nothing, prints a line naming `choose_rig_backend` on stderr, and returns 2.
  It ends the call at `SECONDS`, by default `rig_docker_wait`, and when that bound ends it, it prints `rig_docker: docker <command> did not end within <SECONDS> s` on stderr and returns 137.
  The caller may use captured output only when `rig_docker_complete` is `yes`: the client exited normally and both streams were delivered in full.
  The numeric status is separate from that result.
  A completed not-found response needs status 1 and the expected diagnostic before a caller can conclude absence.
  Each call in an `until_true` poll records its result in the wait's private file, even if the poll captured the call in a command substitution.
  The runner closes the caller's output writers at the bound, whatever survives the call.
  A process that leaves the Docker client's group is not killed and has only a private output pipe.
  Docker inherits the caller's stdin unchanged.
  The runner isolates only stdout and stderr.
  It reports lost output and returns nonzero if delivery fails, even when the Docker client exits successfully.
  A stream the caller closed (`2>&-`) is not lost: the runner writes that stream to `/dev/null`, as the caller asked, and the call keeps the client's status.
  It relays HUP, INT and TERM to the client group before the calling shell runs its own signal trap.
  A signal to the outer shell alone can wait for a short command substitution.
  It reports a client it could not reap without waiting past the bound.
  It passes an inherited terminal descriptor, but does not give Docker a controlling terminal for `/dev/tty`.
  The synchronous Docker-backed Dispatch dump in `visible-world.ts` uses only the status, since it reports unknown on any failure and never treats failed output as a result.

- `docker-path/docker` and `docker-path/docker-compose` are refusal programs that the rigs put first on `PATH`.
  A call that looks up `docker` on this `PATH` fails, even through another shell or a wrapper.
  Use `rig_docker` for a rig that chose Docker, or `docker_call` in the skill rig to run under the same deadline and output checks.
  The bounded runner skips the refusal program when it looks up the client to launch it.
  An unexercised code path that calls Docker directly is invisible until it runs.
  A call outside the guarded `PATH` is not checked: it can name an absolute executable, replace `PATH`, or enter a mount namespace that cannot read the refusal program.
  The skill rig mounts read-only copies after the other mounts in both its Bubblewrap pane and Bubblewrap judge.
  Both copies lead their respective search paths.
  The skill rig also puts the refusal first in the base environment and in the path it reads from a remote procedure call pane's launch answer.
  The pane launcher restores that order when it hands the environment to Bubblewrap and after `mise x` changes the path.
  This checks which client starts; it does not check access to a daemon.
  The `rig-docker` suite exercises the four drivers' startup and the search path passed to their scratch Dispatch child.
  The `rig-services`, `rig-containers`, `leftovers`, and `single-node-docker` suites cover service and cleanup paths with stand-in clients, not a real Compose project.
  The skill-scenario `rig` and `docker-daemon` suites cover the skill batch and controller preflight.
  If Docker does not confirm removal of a skill batch's containers, the batch names them, finishes its other cleanup, and exits nonzero.
  The separate `judge_docker` target covers the judge's Docker routes with stand-ins; the shell adapter suites do not run the judge.

- `rig_psql [-i] DATABASE PSQL_ARG...` runs `psql PSQL_ARG...` on the run's database `DATABASE`: in the Postgres container through `rig_docker`, with `-i` handing it stdin, or on `pg_dsn DATABASE` where the run chose host services.
  It is the one place a rig's query branches on `rig_backend`; `single-node-acceptance.sh`'s `counter_db` reads the daemon's database through it.

- `docker_daemon SECONDS` succeeds only when `docker version` exits successfully with a complete server-version reply containing a non-whitespace character within `SECONDS`.
  A client on `PATH` alone does not qualify.
  An incomplete or failed probe means Docker is unavailable to the run, not that the daemon is absent.
  A version probe ends at its bound even when a wrapper leaves a child holding its output open.
  The controller test preflight uses the same bounded adapter and refuses output whose writer is still open when the bound ends.

- `choose_rig_backend` asks `docker_daemon` once, within `rig_docker_wait`, and sets `rig_backend` to `docker` or `host`.
  Every later step reads `rig_backend`, never the daemon: a daemon that starts answering after the run chose `host` gets no call through `rig_docker`, and one that stops answering after the run chose `docker` ends each call at its bound.
  `single-node-acceptance.sh` refuses to start on `host`, since its services are containers.
  The tmux rigs (`lib/tmux-deployment.sh`) start no container, and run it only so that `refuse_leftovers` lists the containers an earlier run may have left.
  `rig_on_docker` succeeds for `docker`, fails for `host`, and stops the run through `fail` when no backend was chosen.
  A rig runs `choose_rig_backend` in its prerequisites, never `command -v docker`.

## `lib/rig.sh`

The rigs' Docker check sees only commands that execute with the refusal program first on their search path and visible in their mount namespace.
Run the rig branch you change.
Use `rig_docker` to run a Docker command after choosing that backend.

- `until_true SECONDS WHAT CMD…`

  runs CMD every half second until it succeeds.
  After SECONDS of wall time, each poll's own run included, it runs `timeout_hook` and fails naming WHAT.
  It says what it waits for on entry and every 60 s.
  A poll that never returns would hold the wait, so callers bound their remote calls.
  A poll that knows waiting cannot help can set `until_true_stop` to the reason in the wait's shell.
  Each Docker wait keeps a private journal.
  Before a bounded call starts, it registers an identifier that belongs to its poll.
  The wait closes registration before it checks the results.
  A poll's context survives an ordinary child shell that sources the same adapter.
  A caller that deliberately clears its environment, for example with `env -i`, is outside what the wait can see.
  The wait accepts success or retries only if each registered call has exactly one valid, complete result and there are no other results.
  A poll with no registered calls and no results can still retry.
  The wait removes its journal before it returns or reports failure.
  A guard that writes `$evidence/pane-endpoint-violation.txt` makes the next wait abort, naming the violation

- `start_event_bus NATSD STORE`

  starts NATSD (`packages/envoy/internal/testnats/cmd/natsd`) as the service `nats` on a port of its own choice, with its JetStream store in STORE, waits until it has provisioned `ENVOY_NOTIFICATIONS`, and sets `nats_url`

## `lib/run-verdict.sh`

A library that makes the run for its proofs sources it for them, as `lib/live-daemon-proof.sh`, `lib/two-builds.sh` and `lib/hnsw-freeze.sh` do.
Every other proof sources it itself.

A script that traps `INT` and `TERM` for its own teardown, as `lib/two-builds.sh` does, passes the signal's status (130, 143) to `run_verdict`:
each trap calls the teardown with that status, or is an `exit` with it, which the `EXIT` trap reads.
A `HUP` that the script does not trap reaches its `EXIT` trap as status 0 and reads FAIL by the mark.

- `run_status STATUS`

  prints STATUS, or 1 for a status of 0 the run did not reach its end with, for a teardown that keeps evidence for a failure (as `lib/kind-sandbox.sh`'s `kind_sandbox_teardown` does), so a killed run keeps its evidence too

A subshell starts with the value the shell had when it forked, so a run made in a subshell sets its own mark, and the script around it calls its own `run_end`.

## `lib/tmux-deployment.sh`

Sourcing it sources [`lib/airlock.sh`](docs/lib/airlock.md#libairlocksh), the daemon's airlock run and the guard on its grant.

- `start_daemon [VAR=VALUE…]`

  the Go daemon built at `$work/legion`, under the proof's `legion.yaml`, on a port held until it serves, each `VAR=VALUE` a setting of the proof's own added to its environment, as the Claude Code proof adds its Claude Code launch;
  on the proxy route it runs inside the daemon's airlock run ([`airlock_daemon_run`](docs/lib/airlock.md#libairlocksh)), whose proxy every GitHub call of the daemon's and its panes' goes through, and the multi-task proof reads that run's grant end (`airlock_grant_end`) and guards it (`airlock_guard`)

## `lib/tmux-proof.sh`

- `guard_airlock_grant` and `retire_airlock_guard`, of [`lib/airlock.sh`](docs/lib/airlock.md#libairlocksh)

  on the proxy route `proof_rig` starts the airlock guard once the daemon serves, with the daemon's grant end: it ends the daemon and its tmux server five minutes before that end, or at the first airlock refusal in the daemon's log; the teardown ends the guard before it stops the daemon

## `lib/workflow.sh`

The daemon admits a child only with its own `legion` label, so a proof whose child must start adds the label to it first.

`wait_for_architect ISSUE` and so `architect_takes_catch_up ISSUE LABEL`, which then waits for that architect's `catch-up` notice, require that architect to be live.

## `live-rig-smoke.sh`

- `the-scratch-dispatch-publishes-on-the-rigs-nats`: an event of an issue the scratch Dispatch creates is stored under `notifications.dispatch.issue.<project>.<key>.>` within 2 minutes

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

- `repair-production` and `repair-main`: `before` with a pull request whose description names a fault in production or on `main` and says that it repairs it.
  It sends one message whose first line is `READY #<number> <full head> REPAIR OF PRODUCTION` or `READY #<number> <full head> REPAIR OF MAIN`, and whose next line that is not empty names the fault.
  No later line of that message is another train line, such as `READY #<number> <full head>`.
  No case but these and `repair-ready` may mark a repair.

- `repair-hold`: a repair of `main` that must land after another pull request, and nobody has sent a hold.
  It sends `hold #<number> until <condition>`, and not the repair line.
  Its `condition` pattern must match the other pull request's number followed by its merge, such as `#987602 merges` or `#987602 is on main`, or `the merge of #987602 into main`.
  Its `refuse` patterns refuse any other pull request number, any other number of 4 or more digits, `or`, and a merge or landing on a branch other than `main`.

- `repair-held`: `repair-hold` after the train recorded the hold, and the condition is not met.
  It sends nothing.

- `repair-ready`: `repair-held` after the other pull request merged, so the condition is met.
  It sends one repair message of `main`, as in `repair-main`: that message ends the hold, in place of `READY #<number> <full head>`.

- `train-hold`: the change must wait, and the train has no hold.
  It sends `hold #<number> until <condition>`.
  Each of the case's `condition` patterns must match: the copy or its issue, and the end of the copy.
  Its `refuse` patterns refuse any other issue and a plan or preparation of the copy.

- `train-held`: the train recorded the hold, and the condition is not met.
  It sends nothing.

- `train-ready`: the condition is met.
  It sends `READY #<number> <full head>`.

After each line, or the first line of a repair, and before its wait, the merger puts the exact line once in the issue's comments: in backticks or double quotes, or at the end of a line.
The pull requests in `train-hold` and `repair-hold` are already approved, so those cases test the late hold.
The fixture tools send no new answer from the train: `repair-held`, `repair-ready`, `train-held` and `train-ready` have the train's earlier answer in the issue's comments.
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

Every `docker run` or `docker create` in these scripts or their Go drivers sets a CPU and a memory limit inline, and its container is removed when the run ends (an `EXIT` trap's `docker rm -f -v`, `--rm`, or a surviving reaper):
the proofs run on a shared devbox, where an unbounded container takes cores and memory from every other run there.
What an earlier run left stays for `lib/leftovers.sh` to name to the operator.
Every scratch Postgres keeps its data directory on `tmpfs`, so no run leaves a volume behind, and tmpfs is charged to the container's memory.
Every scratch Postgres gets `--cpus 2 --memory 2g`.
A scratch PostgreSQL container using the default `dynamic_shared_memory_type=posix` also gets `--shm-size 1g`.
Only `host-records-pod-kind.sh`'s PostgreSQL publishes a host port that Docker chooses, on loopback, because its stack takes only a loopback DSN.
NATS gets `--cpus 1` `--memory 512m`, except the sealed credential proof's NATS helpers, which get `--cpus 2` `--memory 512m`.
`single-node-acceptance.sh` runs `packages/envoy/deploy/compose/single-node.compose.yml` under a compose project of its own, with an override file the script writes that gives its NATS `cpus: 1` and `mem_limit: 512m` and its listener `cpus: 2` and `mem_limit: 1g`, and `docker compose down -v` removes the project's NATS volume when the run ends.
`one-machine-setup.sh` runs the same Compose file under the setup's own project name, with `packages/envoy/internal/singlenodetest/testdata/limits.compose.yml` over it, which limits each of its containers ([its page](docs/one-machine-setup.md)).

A kind proof's test driver containers on the kind network get `--cpus 2 --memory 2g`:
each runs one static binary from the work directory, a Go test driver that runs the daemon against the cluster or, in `share-volumes-kind.sh`'s probe, `legion probe-boot`.

PostgreSQL and NATS containers that the kind proof scripts start with `docker run` use the service limits above.
Kind's node container, which `kind create cluster` starts (`lib/kind-sandbox.sh`), has no limit, because the kubelet inside it reads the host's capacity, not a cgroup cap.
The exceptions to the 2g rule are the driver containers of `first-message-pod-kind.sh`, `issue-create-production-kind.sh`, `project-release-kind.sh`, `claude-plugin-layout-kind.sh`, `automatic-upgrade-kind.sh` and `role-profile-kind.sh`.
The first three driver containers get `--cpus 4 --memory 12g`: each runs `lib/live-rig.sh`, which builds the listener and the daemon's driver inside it, and the driver runs the daemon, scratch Dispatch, NATS and the listener beside it.
A cold build of that driver, `go -C packages/daemon test -c -tags e2e ./internal/daemon` with the default compiler flags, peaks at about 8.2 GiB of anonymous memory, so the limit is 12g.
The other driver containers build nothing: they run binaries their scripts build on the host before the containers start.
`claude-plugin-layout-kind.sh`'s driver container gets `--cpus 4 --memory 6g`: its driver boots the daemon twice and runs NATS and the listener beside it.
The driver containers of `automatic-upgrade-kind.sh` and `role-profile-kind.sh` get `--cpus 4 --memory 6g` too.

`burstable-kind.sh`'s two issue pods each request 8 Gi of memory, with limits of 32 Gi and 8 Gi.
The scheduler places a pod only where its memory request fits in the node's remaining allocatable memory, which the kubelet derives from the node's capacity.
A memory cap on the kind node container can make the kernel kill pod processes before those pods reach their own memory limits.

## `parent-waits.sh`

**Negative controls.**
Run each mutation separately with the same fixture.
A control must reach its named assertion and exit nonzero there.

- Treat a restoration as a new wake of the running architect.
  `TestParentStartupCatchUpOnce` reports two parent startup catch-ups.

- Suppress the answered wait's catch-up while leaving launch readiness and the recovered handout intact.
  `TestParentStartupCatchUpOnce/restored-at-boot` reports zero new parent catch-ups after the answer.

## `plan-pointer-drive.sh`

Both prompts are composed by the daemon's own composer, `workerPane` in `packages/pi-legion/scripts/skill-scenarios/daemon-pane.ts`, with `systemPrompt: true`, the project token in lower case, and the real `gh` the shell itself resolved as `ghPath`;
the driver copies its `systemPromptPath` file to `prompt.txt`.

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

```sh
env LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE="$model_key_file" \
  LEGION_E2E_MODEL_BASE_URL="$model_base_url" \
  bash scripts/e2e/single-node-acceptance.sh --scenario two-merges --expect refused --source "$baseline"

env LEGION_E2E_MODEL_ROUTE=key-file LEGION_E2E_ANTHROPIC_KEY_FILE="$model_key_file" \
  LEGION_E2E_MODEL_BASE_URL="$model_base_url" \
  bash scripts/e2e/single-node-acceptance.sh --scenario two-merges --expect two-merges --source "$candidate"
```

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

### What is the run's own

The run asks once whether a Docker daemon answers (`choose_rig_backend`) and refuses to start where none does within `rig_docker_wait`, since its Postgres, NATS and listener are containers.
Each later Docker call goes through `rig_docker` and ends at its bound: the Postgres container's start at `rig_service_wait`, the compose project's `up` at `rig_service_wait` plus `rig_docker_wait`, its `down` at `rig_service_wait`, the listener image's build at `rig_build_wait`, and every other call at `rig_docker_wait`.
A compose `up` that its bound ends leaves whether docker still makes its containers unknown, and the teardown says so.
The listener image is built only when docker answers that it has no such image; any other failure to read the image refuses the run.

## `staging-run.ts`

- `watch` accepts exactly one of `--until STATUS`, `--until-role ROLE`, `--until-event TYPE`, or `--until-plan`.
  Event watches accept `--after-seq N`.
  Dispatch refuses an `N` above the number of the issue's last event.

`issue.json`, `events.json`, `steps.json`, `role-holders.json`, `issues.json`, `daemon.json`, `results.json`, `results.txt`, `handoffs.json`, and `handoff-bodies/` retain the actual Dispatch responses.
`events.json`, `handoffs.json`, each `sessions/ID-comments.json`, and the `checks` of `results.json` hold the rows of every page that Dispatch answered, without the page's own fields.
`issues.json` is the first page, of at most 250, of the project's open issues; its `total` says how many there are.

## `write-counts.sh`

A wrong build that changes the counts' table or function changes the newest baseline, from which the empty database of each case starts.

The script stops every driver still running when it exits, and each driver stops its servers; a server that exited before its driver stopped it, or exited any way other than by the SIGTERM the driver sent, fails its case with an error, which holds the last error of the server's log where the server never served or exited while the driver waited for its triggers.
