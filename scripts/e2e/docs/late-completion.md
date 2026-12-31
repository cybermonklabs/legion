# late-completion.sh

- `late-completion.sh`

  a completion the `legion` tool sends after the issue moved on is answered for the phase the role left (dispatch://INFRA-3146), driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names, a `nats-server` of the run's own and the real Dispatch server this checkout builds, with real implementer, tester, reviewer, architect and merger panes under the real `legion worker-shim`, each answered by a model stand-in of the driver's own that calls the shipped `legion` tool.
  The four phase workers use `omp --mode rpc` by default and Claude Code under `--claude`; the architect stays on real Oh My Pi in both modes:
  the implementer completes implementing with its report at the commit the issue's shared jj workspace stands on, pushed to `legion/<issue>@origin`, and the daemon writes that report under the pane's session: with an OLD tree as the implement record, and where no OLD tree is given as the report of the launch the upgrade imported, after which the engine starts the tester's step;
  with the tester's commit, pushed nowhere, now the commit that workspace stands on, the finished implementer calls `handoff_complete` again with the same report, given a second turn by `legion claims deliver` with an OLD tree and, where none is given, going on in the turn the engine's own task began, and that repeat writes no second report: with an OLD tree the tool runs none of its push checks for the phase the implementer left and sends the head its report names, and the call is answered `409 HANDOFF_ALREADY_RECORDED`, the answer of every retry of a completion taken, in one request with no second record written, which the daemon's own line for each answer counts; where no OLD tree is given the engine holds the issue's step plan instead of its phases row, so the tool refuses the repeat itself and the daemon answers no request of it;
  the tester completes testing with its report, the daemon writes the test record, and the issue moves to `reviewing`; where no OLD tree is given the tester is the worker the engine launched for the testing step, its completion carries the report identity its task named, and Dispatch holds that report for the step's launch;
  the finished tester, given a second turn the same way, calls `handoff_complete` again with the same report, and no second report is written: with an OLD tree the call is refused `409 HANDOFF_ALREADY_RECORDED` in one request, and where no OLD tree is given the route its task named answers the receipt its launch already holds, the same one, and Dispatch's rows do not change.
  Needs Oh My Pi (`LEGION_OMP_PATH`), `jj`, `git` and `bun`; `--claude` also needs Claude Code (`LEGION_TEST_CLAUDE`).

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/late-completion.sh     # → "late completion e2e: PASS in <n>s", exit 0
```

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_CLAUDE=/opt/claude/bin/claude \
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/late-completion.sh --claude     # → "late completion e2e: PASS in <n>s", exit 0
```

dispatch://INFRA-3146's live proof that a completion the `legion` tool sends after the issue moved on is answered for the phase the role left: the Verification check `c-late-completion-real-tool`.
A finished implementer that completes again with its report while the issue is in `testing`, with the tester's commit as the commit the issue's shared workspace stands on, is answered by the daemon and not by the tool's push checks, which a phase the role left runs none of: `409 HANDOFF_ALREADY_RECORDED`, the answer of every retry of a completion taken (the contract entry 20261218082832), in one request, at the head its report names, with no second record written.
That holds where an OLD tree gives the issue a phases row the daemon moves.
Where no OLD tree is given, the engine serves the issue as a plan of task steps and moves no phases row, so the tool itself refuses both the repeat and a completion of a claim no imported launch serves, and the proof holds the same outcome there: the refusal, no request the daemon answered, and no second report.
A finished tester that completes again is answered the same in one request.
Unit tests already hold each half: `packages/pi-shared/src/handoff-record.test.ts` the commit the tool sends for a phase its claim has left, and `internal/api/handoff_test.go` and `internal/workflow/handoff_test.go` what the route and the engine answer such a completion.
None of them runs the tool a pane loads against the daemon a pane talks to, and that is what this proof is for.
It runs on Linux with `go`, `awk`, `tar`, `jj`, `git`, Bun with the checkout's dependencies, and `python3`.
It needs no Docker, cluster, GitHub or tmux.
`LEGION_OMP_PATH` is required and means what it means for [`claim-compaction.sh`](./claim-compaction.md#claim-compactionsh).
`--claude` also needs `LEGION_TEST_CLAUDE`, an executable Claude Code, and takes `LEGION_TEST_OMP` as `LEGION_OMP_PATH` only when `LEGION_OMP_PATH` is unset.
`LEGION_TEST_PG_DSN` is required, its host must be loopback, and, as for [`handoff-records.sh`](./handoff-records.md#handoff-recordssh), the driver also creates Dispatch's own database on that server, so the DSN's role must be allowed to create databases and the server must offer `pgvector`.
The broker is the run's own.
The Bazel target `//packages/daemon/internal/daemon:daemon_step_models_chain_test` tests the Claude Code mode without this script.
The target starts its own PostgreSQL store.
The target's declared `omp` and `claude` tools name `LEGION_TEST_OMP` and `LEGION_TEST_CLAUDE` (`bazel/tools/defs.bzl`), so no job installs either for it.
With `LEGION_E2E_NATS_URL` unset, the test takes the package's own broker (`workflowNATS`).
The target's runner, `packages/daemon/internal/daemon/step-models-chain-run.sh`, sets `LEGION_E2E_DAEMON_LOG` to a file in the evidence directory it makes for `TestStepModelsLive`, which runs after this test, so this test makes `late-completion/` inside that directory first and writes its daemon, Dispatch and pane logs there, apart from that test's own.
The proof waits on no clock of its own beyond the 3 s it watches, where no OLD tree is given, after the completion of a claim no imported launch serves, for a request of the daemon it must not carry.
The four checks are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s;
before them the script refuses an unknown argument or a missing option value with exit 2, a `--claude` run whose `LEGION_TEST_CLAUDE` names no executable, and a host with no `bun`, no `jj`, no `git` or no `node_modules`, and exports `LEGION_E2E_REPO_ROOT`, the checkout the driver builds Dispatch from.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | what [`claim-compaction.sh`](./claim-compaction.md#claim-compactionsh)'s holds, in the same words and with the same refusals |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestLateCompletionsThroughTheRealLegionToolLive`, or under `--claude` of `TestLateCompletionsThroughTheRealClaudeLegionToolLive` (both `internal/daemon/late_completion_live_test.go`, `-tags e2e`) |
| `proof` | the steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>`; `step3` and `step7` run only where no OLD tree is given |

The driver boots the whole daemon through `run`, the function `legion start` calls, over the real Dispatch server this checkout builds, run as [`handoff-records.sh`](./handoff-records.md#handoff-recordssh) runs it, on a database of its own, with `dispatch_url` at it.
With no argument, each pane is a real `omp --mode rpc` under the real `legion worker-shim`, started by the package's own local runtime (`internal/daemon/localruntime_live_test.go`) with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` in an Oh My Pi profile of the run's own, and told the same Dispatch as `DISPATCH_URL` and `DISPATCH_TOKEN_FILE`, as the tmux runtime tells a pane its daemon's Dispatch.
Under `--claude`, the implementer, tester, reviewer and merger are real Claude Code panes: `legion claude-bridge` around the pinned Claude Code under the same shim, started by the same local runtime through the shipped Claude Code launcher, with the claude-envoy MCP plugin this checkout builds and the same Dispatch.
Claims outside this driven role set use the spare model stand-in.
In both modes each pane registers with the boot credentials the daemon gives its launch.
For the four driven phase workers under `--claude`, `heldTurn` checks a Claude Code session id, its matching transcript, this checkout's plugin contract and every recorded local-runtime launch on `claude`.
The architect remains a real Oh My Pi pane in both modes.
Where no OLD tree is given, the fixture is the store of the release before: the issue in `implementing` with the step plan that release held, the implementer's claim live in the session it recorded, and that session's pane running under this runtime, which outlives the upgrade as a pane does when its daemon restarts; `st.Migrate` then runs the upgrade's own capture, which stages the import of that retained launch, and the daemon boots on the imported tree and sends it to Dispatch.
The architect is queued through an ordinary workflow-owned start, not operator spawn.
With an OLD tree the fixture is the two-tree seed, which queues the architect and implementer through ordinary workflow-owned starts, not operator spawn, seeded claims or seeded boot tokens.
Each Claude Code pane's `TMPDIR` is a directory of its own from `internal/testtmp`, short enough for the bridge's inbox socket: under the run's `TMPDIR` where it fits, else under `/tmp`.
Each pane's model is a stand-in of the driver's own that answers an armed turn with a `tool_use` block for the operation the step selected: `handoff_complete` with its report for completions, and the chained calls a step arms in one turn.
The host receives the same tool-call events as the plugins' own pane harness scripts (`packages/pi-shared/test/omp-harness.ts`, `messageStream`), so every request uses the shipped plugin's normal argument checks, grant and post.
The call names the tool as the request offers it, which Oh My Pi spells `_legion` to an Anthropic Messages endpoint on the build measured.
Claude Code offers it as `mcp__legion__legion`.
Where Claude Code lists that tool as deferred instead, the stand-in first answers with a `ToolSearch` call whose input is `{"query":"select:mcp__legion__legion"}`, and it makes the `legion` call in its answer to the search's result, once that request offers the tool.
The stand-in never calls a deferred tool directly: a search that leaves the tool unoffered fails the step, naming the tools the request offered.
A later turn of the same pane calls the tool directly where its request offers it.
The tool's answer comes back to the stand-in as the next request's tool result, which the step records, and the stand-in answers it with the call the step chained to it, or else with a line of prose; a completion the daemon took owes the claim nothing, so the phase-stall reminder adds no turn.
The daemon writes each handoff record from the completion's report to Dispatch under the pane's own session (Oh My Pi's or Claude Code's), the session its claim registered: a body naming the pull request's head under `head`.
For each completion the daemon writes one line, `api: handoff completion answered`, naming the record it wrote (none for a refusal) and the commit the call carried, the status and code it was answered with, `took` (the time from arrival to answer, integer nanoseconds in the JSON log) and `started` (each role whose next-step start that completion queued, joined by `+` where a join started two (`tester+reviewer`), empty otherwise), and the proof reads every answer from that line and from the tool's result, and each record back from Dispatch.
Every answer has both fields, refusals included.
Another start the fact queues, such as a child's architect revival, never sets `started`.
The route's response body is unchanged.
The seed is one issue in `implementing` on an open pull request at the implementer's pushed head, which GitHub's stand-in answers mergeable and clean.
Where no OLD tree is given, the upgrade's own capture imports the implementer's retained launch, and the task engine serves that claim; with an OLD tree the workflow starts its architect and implementer through the ordinary launch path.
With an OLD tree the implementer's completion starts the tester, and the tester's pass starts the reviewer, which the engine requires of a late completion (workflow's `leftItsPhase`); where no OLD tree is given the implementer's completion starts the tester as the step worker of the imported plan, under a claim token of its own, and the proof reads no reviewer after the tester's own completion.
The panes' working directory is the issue's one jj workspace, which every role of the issue shares, as in a pod.
Its `@-` is first the implementer's commit, on `legion/<issue>` of an origin of the run's own (a bare git repository), with `legion/<issue>@origin` at that commit, which the implementer's completion in `implementing` is held to;
that commit is the pull request's head, which every record names.
The origin takes the branch with a fetch of its own from the workspace, and the workspace then fetches the origin, which leaves both where a push leaves them and runs no pre-push hook: a run's own origin under `TMPDIR` publishes nothing for a pod's leak guard (`/opt/legion/bin/git`) to read.
Step 2 then puts the tester's commit on top of it, pushed nowhere.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `step1-the-implementer-whose-retained-launch-the-upgrade-imported-completes-implementing-through-the-real-tool-at-its-pushed-head` | the implementer's pane, the one the release before left running, takes its implementing task, its turn held at the stand-in; where no OLD tree is given that task is the engine's own to the claim the upgrade imported, which the proof waits for and never delivers itself; then the turn calls `handoff_complete` with its report, naming the workspace's `@-` | the imported launch stands for the claim's own session and generation, with its task row unended and the attempt's plan of three steps in Dispatch; the tool's answer is no error; the daemon's line is `status=200` at that head; Dispatch holds the report for that launch, its facts the completion's, with nothing left staged; and the engine's next step, the tester's, started as its own claim; where no OLD tree is given, the completion requests that reached the daemon's address in the step, counted where they arrive rather than where they are answered, are the one the daemon answered |
| `step2-the-finished-implementer-calls-handoff-complete-again-over-the-testers-commit-in-the-shared-workspace` | the driver commits the tester's notes in the shared workspace, on top of the implementer's head and pushed nowhere; then the finished implementer calls `handoff_complete` again with the same report: with an OLD tree in a turn `legion claims deliver` gives it, and where no OLD tree is given in the same turn the engine's task began, held at the stand-in until the tester's commit stands | the workspace's `@-` the tester's commit, its parent the implementer's head, and `legion/<issue>@origin` still that head; the tool's answer and every line the daemon wrote for the implementer's claim from the delivery to 3 s after the tool answered, recorded for step 6; where no OLD tree is given, the turn the engine's task began has ended by then, and the daemon answered one request in the whole of it, step 1's completion, and the completion requests that reached its address in that whole turn, counted where they arrive, are that one; the issue standing where it stood, and the implementer's launch still holding only step 1's report (with an OLD tree, the newest `implement` record still step 1's) |
| `step3-the-testers-completion-is-refused-while-no-imported-launch-serves-its-claim` | the tester the implementer's completion started takes its testing task, its turn held; released, the turn calls `handoff_complete` with its report and no report identity, which is the route a legacy claim uses | the tool's answer an error, naming that the daemon's record of the issue holds no completion phase for the claim, which is what a claim no imported launch serves is told; no request of it the daemon answered in the 3 s after; the staged reports still only the implementer's, so the refusal wrote none |
| `step4-the-tester-the-task-engine-launched-completes-testing-through-the-real-tool-naming-its-own-test-report` | with an OLD tree, the tester's held turn is released and calls `handoff_complete` with its test report over the legacy route, which carries no report identity; where no OLD tree is given, the same turn goes on to a second `legion` call, which carries the `task_report` identity the engine's task named, with verdict `pass` and its report | with an OLD tree: the tool's answer is no error, the daemon's line is `status=200`, the issue's phases row holds the tester's record, and the issue moves to `reviewing`; where no OLD tree is given: the task named a report identity; the tool's answer is no error; Dispatch holds the report for that launch, its facts the completion's, with nothing left staged, the receipt naming the tester's own session, and the receipt's status `accepted`, which is the engine's own route taking it |
| `step5-the-finished-tester-calls-handoff-complete-again-and-writes-no-second-report` | with an OLD tree, `legion claims deliver` gives the finished tester an operator's task, whose turn calls `handoff_complete` again with verdict `pass`, the same report and the same report identity; where no OLD tree is given, the same turn goes on to a third `legion` call that repeats the report its launch already wrote, with the identity its task named and no operator delivery | the tool's answer, which where no OLD tree is given is step 4's own receipt again, every line the daemon wrote for the tester's claim in that turn, recorded for step 6, and Dispatch's whole report inventory for the issue unchanged; the tester's launch still holding only step 4's report (with an OLD tree, the newest `test` record still step 4's); the issue standing where it stood |
| `step6-each-answer-is-the-branchs-head-in-one-request` | the answers steps 3, 2 and 5 recorded | with an OLD tree: the finished implementer's repeat in one request, refused at its own head and not the tester's commit its workspace stands on, and the finished tester's repeat refused `409 HANDOFF_ALREADY_RECORDED` at that head in one request; where no OLD tree is given: the completion of the claim no imported launch serves and the finished implementer's repeat each refused with no request the daemon answered, and the finished tester's repeat answered the receipt its launch already holds, the same one step 4 read back |

| `step7-the-daemon-itself-refuses-the-completion-of-a-claim-no-imported-launch-serves` | the proof registers a session on the tester's own claim, the one the release before left with no import of its own, takes a grant for it and posts `POST /legion/v1/handoff/complete` with the same test report | the daemon's answer `409 HANDOFF_NO_RUN`; the staged reports still only the implementer's, and the implementer's Dispatch receipt unchanged, so the refusal wrote nothing |
Steps 2 and 5 judge no code of their own, and step 6 names every answer that is not this branch's in one failure, so a negative control's run reads every answer.
Step 7 drives the daemon's own route for a claim of the same role that no imported launch serves, so the refusal the engine's workers never reach from a pane is still read back, beside step 4's report of a native tester with its current authority.
What the proof stands in for lies outside the completion: the broker is the script's native `nats-server` (in CI, the package's own broker), GitHub is the REST stand-in the issue proofs share (`liveGitHub`, in `internal/daemon/live_issue_proof_test.go`), which this driver starts for the one pull request (mergeable, its merge state `clean`, listed open on the issue's branch for the implementer's completion to read, and taking the review the daemon posts), the origin is a bare git repository of the run's own, Envoy's listener is the package's `noticeListener`, the two Apps' tokens are placeholders, and each pane's provider is a stand-in of the driver's own.
`LATE_COMPLETION_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`), each pane's (`panes/`) and the driver's output;
the run's work directory, the driver binary among it, is under `TMPDIR` too.

## Explicit server and plugin trees

The default invocation uses a same-tree, in-process daemon and local runtime.
An explicit `--server-ref REF` or `--plugins-ref OLD` selects the real-host Job route instead.
These modes need a real `tmux` executable and use an isolated tmux socket, HOME, state directory and workspace under the run's `TMPDIR`.

Explicit-tree runs require a clean committed client/driver checkout and independently supplied expected commits/trees before any build.
Set `TWO_TREE_EXPECT_CLIENT_COMMIT` and `TWO_TREE_EXPECT_CLIENT_TREE` from the pushed H record.
For each row, set `TWO_TREE_EXPECT_SERVER_COMMIT` and `TWO_TREE_EXPECT_SERVER_TREE` from that row's retained R record or pushed H record, as appropriate.
An OLD row additionally sets `TWO_TREE_EXPECT_OLD_COMMIT` and `TWO_TREE_EXPECT_OLD_TREE` from its retained inventory entry.
Do not derive these expected values from the refs selected inside the proof Job.
H/H rows intentionally use equal declarations; R/H declarations retain R's distinct tree so an accidental H server fails before building.
These requirements do not change the no-flag hosted invocation.

```sh
bash scripts/e2e/late-completion.sh --server-ref "$H"
bash scripts/e2e/late-completion.sh --server-ref "$H" --claude
bash scripts/e2e/late-completion.sh --server-ref "$H" --plugins-ref "$OLD"
bash scripts/e2e/late-completion.sh --server-ref "$H" --plugins-ref "$OLD" --claude
```

The [receipt checker](lib/two-tree-required-pairings.md#canonical-retained-h-and-r-continuation-policy) describes the separate canonical R/H rollback receipts.
A `--server-ref "$R"` run forces new H launches on R and reports their observed registration outcome.
R also keeps a fresh registration when it has no plugin pair to relaunch onto.
The deployed backend and the daemon's plugin pair determine whether Legion can relaunch the pane.

The same `LEGION_OMP_PATH`, `LEGION_TEST_PG_DSN` and optional `LEGION_TEST_CLAUDE` inputs apply.
The caller provisions both hosts before these commands.
Only the model and GitHub endpoints are stand-ins; Dispatch, PostgreSQL, NATS, the daemon process, tmux, host, worker shim and shipped plugins are real.

The wrapper fetches a selected tag by its full named tag ref and resolves `REF^{commit}` before any host starts.
An unresolvable ref or refused selected-tag fetch exits 2 with `FAIL server-ref` and starts no host; an existing local tag is not a fallback, and an already-resolved H commit with no tag of that name requires no tag fetch.
It fetches main's history, computes each build's release-order stamp with `scripts/daemon-contract-order.sh --stamp`, and only then archives that tree under `TMPDIR`.
A missing history or failed stamp is a prerequisite failure, not permission to build with id-order numbering.
The binary is explicitly a source rebuild, not the published release archive.
The fixture seed also creates the initial project pause through the selected release's own `Store.Pause` and `pause.StopRow`.
An OLD or R seed therefore pauses its native store without H's claim-row reader or H migrations; an H seed pauses an H-shaped store.
The first selected daemon still loads that real pause before fresh launches, probes its own plugins, selects the declared launch plugins and ends the pause through its native operator HTTP resume route.

Each daemon and helper build links its own stamp as `github.com/cybermonklabs/legion/packages/daemon/internal/api.contractOrder`.
The input manifest records the resolved commit, tree, stamp, source-derived `sourceContract`, observed binary `contract`, binary digest, `legion version` output and `legion version --contracts` entry map.
The live constructor hashes and invokes the selected server, client and optional OLD executables, then checks their observed versions/maps against the input and separate source evidence.
`build-identities/<server|client|old>/source-contracts.json` binds each generated entry/order map to its resolved source commit, tree, contract number and main basis.
It is a provenance artifact, not a file embedded in JavaScript.
The normal packed `pi-legion` and built `claude-envoy` manifests carry `legion.daemonApiVersion`; `prepareProfile` reads each actual field and requires it to match that build's observed Go contract number.
`pi-envoy` and bundled dependency code need no invented contract field.
The proof records package names/versions, source commits, actual manifest fields, canonical package paths, and manifest/bundle digests separately from the Go map.
Before a support run, the wrapper prints the selected server's actual contract-entry paths and the source of the defect-calls and unread-merger-completion entries where present.
A missing required completion entry is an immediate pairing failure, never a different label on the binary.

The tmux runtime starts helpers from its daemon's executable, while a deployment can pin its worker image separately from its daemon image.
The harness therefore records the running daemon's `/proc/<pid>/exe` digest, then atomically renames the helper binary over its launch path without replacing the running daemon's inode.
Every observed pane must actually run the declared helper digest, including its Claude bridge where present.
A digest or recorded tree different from the row's declaration fails `tree-identities` or `pane-identities`.
`TWO_TREE_CONTROL=server-is-client` substitutes the client build for the declared server and must fail `tree-identities` when their trees differ.
The expected commit/tree declarations are required independently of the selected refs, including OLD when present.

The harness resolves the selected Oh My Pi profile before exec.
For Claude it resolves the plugin directories and writes a launch-specific MCP config on the canonical bundle path before exec.
The pane reader obtains the immutable selection from the actual host's environment or command line, and for Claude also observes an MCP process on that bundle path.
It records the host PID and process start time, rehashes the launch-selected package files, and compares the session's actual registration contract with their build.
It never infers a retained process's profile from the harness's current selection.
Registration proves the reported contract; `read_build` reports package name, version and plugin/daemon contract numbers.
Neither reports a source commit or bundle digest.
`PluginDigests` therefore holds launch-selected file hashes for the strict retained-pane comparisons, not observed loaded bundle bytes.
The proof prints `loaded-bundle-sha256=unavailable`; exact loaded-byte identity remains an observation the shipped runtime does not supply.
Before a pass receipt, the implementer's real `read_build` result is captured and checked against its actual launch-selected manifest, registration and the observed daemon contract.
The driver requires unchanged session, pane/helper/host processes and package paths/hashes across that call.

Before hosts start, the proof records the conditional prediction for a fresh registration using those exact build contracts and tmux's source predicates.
On tmux, differing contracts normally refuse registration and relaunch; Claude's Kubernetes no-plugin-install exemption does not apply.
An observed refusal proves that fence, not acceptance of a fresh H pane.
A fresh acceptance that contradicts the source prediction also fails; a retained claim is labelled separately and is not counted as fresh registration.
The canonical R/H expectation is `retained-h-and-r-continuation`, whose complete rollback receipt the checker binds to the exact canonical build, host and original promise.
An old pane already mid-turn at the daemon swap is a separate lifecycle observation: its real calls must demonstrate the mid-turn exemption, and its subsequent registration or relaunch is recorded separately.
Neither a synthetic contract nor a synthetic exemption is used.

With `--plugins-ref OLD`, OLD supplies the first daemon, plugins and helpers.
The proof runs twice, each run on a store, issue and evidence directory of its own, and swaps OLD for the selected server, H by default, in each.
The runs share the proof's one broker, which the second run empties before it creates its stream.
So an OLD row builds nats-server v2.15.4, the version `packages/envoy` pins; 2.15.3 is the oldest release whose stream delete a following create cannot race, and the reset refuses an older broker.
OLD holds one claim's phase task while another claim of the issue is in a turn in the working copy they share, so the early retro and the merger are never mid-turn together.
In `old-early-retro`, the implementer's early retro is held across the swap, and OLD's own log shows the merger's merging task held behind that turn.
The retained OLD retro reports under the server's mid-turn exemption; the server relaunches the idle OLD merger, and the relaunched merger takes its merging task on the current plugin.
In `old-held-merger`, OLD takes the early retro's report first; the merger's merging turn is held across the swap, and that OLD merger makes its first owed completion in verifying.
Each run records the held pane's session id, pane/helper/host PIDs, host process start time, launch-selected plugin file digests, registered contract, requests, answers and state before and after the swap.
Matching contracts require the observed no-relaunch path; mismatching contracts require the observed stale refusal and relaunch before the current plugin takes its next task.

### Continuous OLD through canonical support

`--via-support` requires both `--plugins-ref OLD` and `--server-ref legion-v27.6.0`.
It uses the same three build slots: `Old` is the actual OLD release, `Server` is canonical support at `6cece6d2631cdcae657df24b08c873a9acc6e08d`, and `Client` is the pushed H checkout.
The independent expected commit/tree declarations above still bind each slot.
Without this flag, the existing two-boot and rollback routes keep their behavior.
The seed input has no new field.
Each selected release builds its native seed API adapter; its seed-source digest hashes the selected base, adapter and engine form, not a modern template substituted for OLD.

On each of the two isolated stores, OLD starts the actual working turn.
The driver retains that same OLD claim, generation, incarnation, session, pane, shim, host, process start, selected package paths/digests and pending delivery/run/entry through boot(R,R) and then boot(H,H).
It keeps the original model call held until H serves it; neither a fresh stale registration nor a replacement counts as retention.
At R and again at H, native supervision separately replaces the idle tester with that boot's own helpers and packages.
Each replacement registers, completes its own real `read_build` call and becomes idle before the next swap.
The final H boot also replaces the held OLD pane after its original turn ends.

For OLD contracts below 312, the first subcase is `old-retro-before-merge`.
OLD's own `sign_off` enters its native retro phase; its original implementer turn survives both swaps and its real H-served completion starts merging.
No retro-beside-merge row is inserted.
The R and H migrations must preserve the run's `retro_beside_merge=false` value.
For releases without `run_retros`, the store evidence records that absence before the native migration creates and backfills the table.
For newer OLD releases, `old-early-retro` remains the native retro-beside-merge case.
In the separate `old-held-merger` subcase, OLD first takes the native retro report, then its actual merger turn survives both swaps.
Both subcases record the actual merger run/entry/commit and H-served record, first owed completion, same-completion refusal and ended-step refusal.

Each boot records its selected and running executable, health contract, native plugin manifests, and the isolated database's actual before/after migration set and run-retro rows.
The continuous receipt records final `server=H`, retained `client=OLD`, `nextClient=H`, `intermediateSupport=R` and `viaSupport=true`.
`expectedBuilds.server` still declares R, `expectedBuilds.client` still declares H and `expectedBuilds.old` still declares OLD.
These names preserve the independent build-slot declarations rather than deriving expectations from the receipt's final serving build.
A two-boot receipt supplies no three-boot evidence.

After integrating and pushing the source, run the following on the existing provisioned real-host runner, once on each host.
Set the expected values from the retained OLD/R identities and the pushed H record before invoking it.
Use the existing runner and its pinned provenance; these commands add no runner, Job or matrix stage.

```sh
export TWO_TREE_EXPECT_CLIENT_COMMIT="$H" TWO_TREE_EXPECT_CLIENT_TREE="$H_TREE"
export TWO_TREE_EXPECT_SERVER_COMMIT=6cece6d2631cdcae657df24b08c873a9acc6e08d
export TWO_TREE_EXPECT_SERVER_TREE=2b1f3a7cf01f1874b66ea4c2271ec0932853d3f3
export TWO_TREE_EXPECT_OLD_COMMIT="$OLD_COMMIT" TWO_TREE_EXPECT_OLD_TREE="$OLD_TREE"
LATE_COMPLETION_RECEIPTS="$RECEIPTS" bash scripts/e2e/late-completion.sh \
  --server-ref legion-v27.6.0 --plugins-ref "$OLD" --via-support
LATE_COMPLETION_RECEIPTS="$RECEIPTS" bash scripts/e2e/late-completion.sh \
  --server-ref legion-v27.6.0 --plugins-ref "$OLD" --via-support --claude
```

Before that real-host run, the smallest compile/static preflight is the following, after all source writers stop.
Run the Go compile on the existing off-pod runner, not in an issue pod; it compiles the one changed package and runs no tests.
The Python parse emits no bytecode or synthetic receipt.
The invalid CLI invocation must exit 2 before a host starts.

```sh
python3 -c 'import ast,pathlib; ast.parse(pathlib.Path("scripts/e2e/lib/two-tree-required-pairings.py").read_text())'
preflight=$(mktemp -d "$TMPDIR/late-completion-preflight.XXXXXXXX")
go -C packages/daemon test -c $(packages/envoy/scripts/nats-server-stamp.sh) -tags=e2e -o "$preflight/daemon.test" ./internal/daemon
bash scripts/e2e/late-completion.sh --via-support
```

After a new native three-boot receipt exists, run the [receipt predicate's derived negative controls](lib/two-tree-required-pairings.md#continuous-old-through-canonical-support).
A fabricated positive is not a native receipt and cannot qualify those controls.
These isolated tmux observations prove no production pod survived replacement.
Each original project/source window still needs its own pod-maker annotation, floor/update/replacement behavior, restore or keep-store condition, paired pins, trigger and rollback-window qualification.
At R and H the pod floor is 296 from the stamped contract-entry order, not the plugin's contract or the filename order.
A completed replacement that ends the original process prevents retained-process credit for that window; it retires no promise and establishes no consumer defect.

## Receipts

An explicit-tree run appends one receipt to `LATE_COMPLETION_RECEIPTS`, or to `receipts.jsonl` in the evidence directory, only after its behavior assertions pass.
An OLD row's receipt is written once both of its runs have passed; a rollback row's receipt requires all four isolated traces.
A row in which a required run skipped writes none.
Its row is `server-ref:<ref>:omp|claude` or `plugins-ref:<ref>:omp|claude`; the rollback driver writes `rollback:<ref>:omp|claude`.
The receipt holds the row's server, client and next-client builds, independent `expectedBuilds`, each run's daemon log and package records under `runs`, and `observations` with schema version `1`.
An explicit continuous OLD receipt also holds `viaSupport=true`, `intermediateSupport=R` and the native ordered OLD/R/H boot, store-transition, retained-turn, replacement and completion events described above.
Every event of a multi-run row names its actual `subcase`.
For rollback, `client` is retained H and top-level `nextClient` is R.
Each run's own `nextClient` and `nextClientPackages` name the actual helpers at its final boot: H for the reapplication trace, R for the reviewer, merger and R-continuation traces.
Each `daemon-boot` separately records its own `launchHelpers*` and `launchPackages`; neither field relabels a retained pane.
The observations contain actual executable identities, daemon health contracts, exact registration/stale-lifecycle/completion log fields, claim snapshots, session/PID/helper/package observations and the checked real `read_build` result.
It retains the loaded-byte evidence limit and any caller-supplied promise resolutions separately; those resolutions are not observations.
See [the observation schema](lib/two-tree-completion.md#receipt-observations).
Any nonempty `TWO_TREE_CONTROL` or `COMPLETION_ROLLBACK_CONTROL` prevents a normal pass receipt.
A control that unexpectedly reaches the receipt boundary fails `control-unexpected-pass`.
One row judges no inventory coverage.
Once the matrix has run, [the receipt checker](lib/two-tree-required-pairings.md) reads every row's receipts against the rollback-promise inventory.
See [the build helper](lib/two-tree-completion.md).

