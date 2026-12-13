# late-completion.sh

- `late-completion.sh`

  a completion the `legion` tool sends after the issue moved on is answered for the phase the role left (dispatch://INFRA-3146), driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names, a `nats-server` of the run's own and the real Dispatch server this checkout builds, with real implementer, tester, reviewer, architect and merger panes under the real `legion worker-shim`, each answered by a model stand-in of the driver's own that calls the shipped `legion` tool.
  The four phase workers use `omp --mode rpc` by default and Claude Code under `--claude`; the architect stays on real Oh My Pi in both modes:
  the implementer completes implementing at the commit the issue's shared jj workspace stands on, pushed to `legion/<issue>@origin`, and the issue moves to `testing`;
  with the tester's commit, pushed nowhere, now the commit that workspace stands on, the finished implementer, given a second turn by `legion claims deliver`, calls `handoff_complete` again, the tool runs none of its push checks for the phase the implementer left and names its own implement record, and the call is refused `409 HANDOFF_NOT_CURRENT_PHASE` in one request, which the daemon's own line for each answer counts;
  the tester completes testing naming its own test record and the issue moves to `reviewing`;
  the finished tester, given a second turn the same way, calls `handoff_complete` again, the tool names its own test record, and the call is refused `409 HANDOFF_NOT_CURRENT_PHASE` in one request;
  the reviewer the pass started, its turn held while its review App's approval moves the issue to `accepting`, then completes, the tool names its own review record, and the completion is taken, which `GET /legion/v1/state` shows on the reviewer's phases row, with the issue still in `accepting`;
  and the architect signs off through its real tool, starting the merger, whose first completion is held until the merge moves the issue to `verifying`, then taken without a handoff record, clearing the owed mark and recording its actual run/entry receipt; a repeat is refused `409 HANDOFF_ALREADY_RECORDED`, and a completion at another commit after the merger's step ended is refused `409 HANDOFF_NOT_CURRENT_PHASE`.
  Needs an Oh My Pi (`LEGION_OMP_PATH`), `jj`, `git` and `bun`, and under `--claude` a Claude Code (`LEGION_TEST_CLAUDE`); no cluster, no GitHub and no tmux, and with no argument no Claude Code, so a Legion pod, a devbox and `e2e.yaml`'s hosted runner all run the default mode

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
A finished implementer that completes again while the issue is in `testing`, with the tester's commit as the commit the issue's shared workspace stands on, is answered by the daemon and not by the tool's push checks, which a phase the role left runs none of: `409 HANDOFF_NOT_CURRENT_PHASE` in one request, naming its own implement record.
A finished tester that completes again, naming its own test record, is refused the same in one request, and a reviewer whose own approval moved the issue to `accepting` before it completed has its completion taken, naming its own review record.
Unit tests already hold each half: `packages/pi-shared/src/handoff-record.test.ts` the record the tool's `findHandoffReport` reads once the issue has moved on, and `internal/api/handoff_test.go` and `internal/workflow/handoff_test.go` what the route and the engine answer such a completion.
None of them runs the tool a pane loads against the daemon a pane talks to, and that is what this proof is for.
It runs on any Linux host with `go`, `awk`, `tar`, `jj`, `git`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no kube context, no GitHub and no tmux, and with no argument no Claude Code, so a Legion pod, a devbox and `e2e.yaml`'s hosted runner all run the default mode.
`LEGION_OMP_PATH` is required and means what it means for [`claim-compaction.sh`](./claim-compaction.md#claim-compactionsh).
`--claude` also needs `LEGION_TEST_CLAUDE`, an executable Claude Code, and takes `LEGION_TEST_OMP` as `LEGION_OMP_PATH` only when `LEGION_OMP_PATH` is unset.
`LEGION_TEST_PG_DSN` is required, its host must be loopback, and, as for [`handoff-records.sh`](./handoff-records.md#handoff-recordssh), the driver also creates Dispatch's own database on that server, so the DSN's role must be allowed to create databases and the server must offer `pgvector`.
The broker is the run's own.
CI's `step-models-chain` job runs the test of the Claude Code mode through Bazel (`//packages/daemon/internal/daemon:daemon_step_models_chain_test`) and not through this script.
There the job's PostgreSQL service is the store, the job's installs name `LEGION_TEST_OMP` and `LEGION_TEST_CLAUDE`, and, with `LEGION_E2E_NATS_URL` unset, the test takes the package's own broker (`workflowNATS`).
The job's `LEGION_E2E_DAEMON_LOG` names a file in the evidence directory of `TestStepModelsLive`, which runs after this test, so this test makes `late-completion/` inside that directory first and writes its daemon, Dispatch and pane logs there, apart from that test's own.
An earlier six-step version of the default proof took 134 s measured in a Legion worker pod (omp/18.16.0) with a warm Go build cache: 50 s building the driver and 78 s of proof, of which building Dispatch was 12 s and those six steps 23 s, the first of them waiting for the implementer's pane to start; the 9f1d4789 negative control's historical run below took 141 s the same way.
These are not measurements of the current seven-step proof or its explicit-tree modes.
The completion checks watch for a second request for 3 s after each tool answer.
The four checks are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s;
before them the script refuses an unknown argument or a missing option value with exit 2, a `--claude` run whose `LEGION_TEST_CLAUDE` names no executable, and a host with no `bun`, no `jj`, no `git` or no `node_modules`, and exports `LEGION_E2E_REPO_ROOT`, the checkout the driver builds Dispatch from.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | what [`claim-compaction.sh`](./claim-compaction.md#claim-compactionsh)'s holds, in the same words and with the same refusals |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestLateCompletionsThroughTheRealLegionToolLive`, or under `--claude` of `TestLateCompletionsThroughTheRealClaudeLegionToolLive` (both `internal/daemon/late_completion_live_test.go`, `-tags e2e`) |
| `proof` | the seven steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, over the real Dispatch server this checkout builds, run as [`handoff-records.sh`](./handoff-records.md#handoff-recordssh) runs it, on a database of its own, with `dispatch_url` at it.
With no argument, each pane is a real `omp --mode rpc` under the real `legion worker-shim`, started by the package's own local runtime (`internal/daemon/localruntime_live_test.go`) with this checkout's `@sjawhar/pi-envoy` and `@sjawhar/pi-legion` in an Oh My Pi profile of the run's own, and told the same Dispatch as `DISPATCH_URL` and `DISPATCH_TOKEN_FILE`, as the tmux runtime tells a pane its daemon's Dispatch.
Under `--claude`, the implementer, tester, reviewer and merger are real Claude Code panes: `legion claude-bridge` around the pinned Claude Code under the same shim, started by the same local runtime through the shipped Claude Code launcher, with the claude-envoy MCP plugin this checkout builds and the same Dispatch.
Claims outside this driven role set use the spare model stand-in.
In both modes each pane registers with the boot credentials the daemon gives its launch.
For the four driven phase workers under `--claude`, `heldTurn` checks a Claude Code session id, its matching transcript, this checkout's plugin contract and every recorded local-runtime launch on `claude`.
The architect remains a real Oh My Pi pane in both modes and drives the real `sign_off` tool call in step 7.
The fixture queues the architect and implementer through ordinary workflow-owned starts, not operator spawn, seeded claims or seeded boot tokens.
Each Claude Code pane's `TMPDIR` is a directory of its own from `internal/testtmp`, short enough for the bridge's inbox socket: under the run's `TMPDIR` where it fits, else under `/tmp`.
Each pane's model is a stand-in of the driver's own that answers an armed turn with a `tool_use` block for the operation the step selected: `handoff_complete` for completions, `sign_off` for the architect, and `read_build` for the next-task check after an OLD-plugin upgrade.
The host receives the same tool-call events as the plugins' own pane harness scripts (`packages/pi-shared/test/omp-harness.ts`, `messageStream`), so every request uses the shipped plugin's normal argument checks, record lookup where needed, grant and post.
The call names the tool as the request offers it, which Oh My Pi spells `_legion` to an Anthropic Messages endpoint on the build measured.
Claude Code offers it as `mcp__legion__legion`.
Where Claude Code lists that tool as deferred instead, the stand-in first answers with a `ToolSearch` call whose input is `{"query":"select:mcp__legion__legion"}`, and it makes the `legion` call in its answer to the search's result, once that request offers the tool.
The stand-in never calls a deferred tool directly: a search that leaves the tool unoffered fails the step, naming the tools the request offered.
A later turn of the same pane calls the tool directly where its request offers it.
The tool's answer comes back to the stand-in as the next request's tool result, which the step records, and the stand-in answers it with a line starting `WAITING`, so the phase-stall reminder adds no turn of its own.
Every handoff record is written to Dispatch's own route as the pane's own session (Oh My Pi's or Claude Code's), the session its claim registered, with a body naming the pull request's head under `head`.
For each completion the daemon writes one line, `api: handoff completion answered`, naming the record and the commit the call carried, the status and code it was answered with, `took` (the time from arrival to answer, integer nanoseconds in the JSON log) and `started` (the role of the next step's worker whose start that completion queued, empty otherwise), and the proof reads every answer from that line and from the tool's result.
Every answer has both fields, refusals included.
Another start the fact queues, such as a child's architect revival, never sets `started`.
The route's response body is unchanged.
The seed is one issue in `implementing` on an open pull request at the implementer's pushed head, which GitHub's stand-in answers mergeable and clean.
The workflow starts its architect and implementer through the ordinary launch path.
The implementer's completion starts the tester, and the tester's pass starts the reviewer, which the engine requires of a late completion (workflow's `leftItsPhase`).
The panes' working directory is the issue's one jj workspace, which every role of the issue shares, as in a pod.
Its `@-` is first the implementer's commit, on `legion/<issue>` of an origin of the run's own (a bare git repository), with `legion/<issue>@origin` at that commit, which the implementer's completion in `implementing` is held to;
that commit is the pull request's head, which every record names.
The origin takes the branch with a fetch of its own from the workspace, and the workspace then fetches the origin, which leaves both where a push leaves them and runs no pre-push hook: a run's own origin under `TMPDIR` publishes nothing for a pod's leak guard (`/opt/legion/bin/git`) to read.
Step 2 then puts the tester's commit on top of it, pushed nowhere.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `step1-the-implementer-pane-completes-implementing-through-the-real-tool-at-its-pushed-head` | the implementer's pane takes its implementing task, its turn held at the stand-in while the driver writes the implementer's `implement` record as that pane's session, naming the workspace's `@-`; then the turn calls `handoff_complete` | the tool answers `{}`; the daemon's line is `status=200` naming that record at that head; the issue in `testing` with the record on the implementer's phases row |
| `step2-the-finished-implementer-calls-handoff-complete-again-over-the-testers-commit-in-the-shared-workspace` | the driver commits the tester's notes in the shared workspace, on top of the implementer's head and pushed nowhere; then `legion claims deliver` gives the finished implementer an operator's task, whose turn calls `handoff_complete` again | the workspace's `@-` the tester's commit, its parent the implementer's head, and `legion/<issue>@origin` still that head; the tool's answer and every line the daemon wrote for the implementer's claim from the delivery to 3 s after the tool answered, recorded for step 6; the issue still in `testing` |
| `step3-the-tester-pane-completes-testing-through-the-real-tool-naming-its-own-test-record` | the tester the implementer's completion started takes its testing task, its turn held at the stand-in while the driver writes the tester's `test` record as that pane's session; then the turn calls `handoff_complete` with verdict `pass` | the tool answers `{}`; the daemon's line is `status=200` naming that record and the head; the issue in `reviewing` with the record on the tester's phases row |
| `step4-the-finished-tester-calls-handoff-complete-again-and-one-request-reaches-the-daemon` | `legion claims deliver` gives the finished tester an operator's task, whose turn calls `handoff_complete` again with verdict `pass` | the tool's answer and the daemon's line for it, recorded for step 6; exactly one line for the tester's claim from the delivery to 3 s after the tool answered, so the plugin's retry, which runs only while the daemon gives no answer, sent nothing more |
| `step5-the-reviewer-pane-completes-after-its-own-approval-moved-the-issue-to-accepting` | the reviewer the pass started takes its reviewing task, which names the test record, and its turn is held while the driver writes its `review` record as its session and publishes the review App's approval of the head, its Legion footer naming that session and head, as Envoy relays a GitHub review; once the issue is in `accepting` the turn calls `handoff_complete` | the issue in `accepting` before the call; the tool's answer and the daemon's one line for it, recorded for step 6; the issue still in `accepting` after it |
| `step6-each-repeat-is-refused-not-current-phase-in-one-request-and-the-late-completion-is-taken-naming-the-review-record` | the three answers steps 2, 4 and 5 recorded, and `GET /legion/v1/state` | each repeat in one request, `409 HANDOFF_NOT_CURRENT_PHASE` naming the role's own record at the head that record names, the code in the tool's answer, the implementer's at its own head and not the tester's commit its workspace stands on; the late completion `200` naming the reviewer's own review record, which the state shows as the reviewer's `handoffRecord` |
| `step7-the-merger-completes-after-the-merge-in-verifying` | the real OMP architect's `sign_off` starts the merger; its turn is held while a real Dispatch child holds the eventual close and the GitHub merge event moves the issue to `verifying`; the merger then calls `handoff_complete`, repeats it, and calls once more at another commit | first completion: one `200` answer at the merge commit with no handoff id, the owed mark cleared, and a receipt matching the actual merging API `phaseEntry` and held delivery generation/entry; repeat: one `409 HANDOFF_ALREADY_RECORDED`; other commit: one `409 HANDOFF_NOT_CURRENT_PHASE`; the receipt, unrelated issue/task records and the cleared owed mark remain unchanged |

Steps 2, 4 and 5 judge no answer, and step 6 names every answer that is not this branch's in one failure, so a negative control's run reads every answer.
In the historical six-step run with `packages/pi-shared/src/handoff-record.ts` at `9f1d4789`, whose tool holds every implementer completion to the commit its workspace stands on, steps 1 to 5 passed and step 6 failed on the implementer's repeat alone, which the tool refused itself, naming the push of the tester's commit and the rewrite of its record:
``the commit this workspace stands on, 045db71a44fd33a31415458fd9df56337ada41b0, is not on legion/LC490B78-1@origin: push it with `jj bookmark set legion/LC490B78-1 -r @- && jj git push --bookmark legion/LC490B78-1`; the handoff's `head` must name that pushed commit, and the newest implement handoff of LC490B78-1 (version 1) names cec03e71d2a48b1858a9710cab8964b60e4e953d, so when that is another commit, write the handoff again with `head` set to 045db71a44fd33a31415458fd9df56337ada41b0 (`dispatch handoff-write --issue LC490B78-1 --phase implement --body-file <file>`); then complete again``.
That call never reaches the daemon: step 2 reads no line for the implementer's claim, and the daemon's only `role=implementer` line of the run is step 1's `status=200`.
Before steps 1 and 2 were in the proof, the run with `packages/pi-shared/src/handoff-record.ts` at `14a2ca93` and the completion route's choice of the phase and its record in `internal/api/handoff.go` at `14a2ca93`, the log line kept, passed the tester's and the reviewer's steps and failed the judging step on both their answers:
the tool names no record of the phase the role left and sends the commit `jj` reads for `@-` instead, and both calls are refused `400 HANDOFF_RECORD_REQUIRED`, one request each:
`api: handoff completion answered issue=LC7F99C1-1 role=tester handoffId="" handoffVersion=0 commit="0000000000000000000000000000000000000000" status=400 code="HANDOFF_RECORD_REQUIRED"`, and the same for `role=reviewer`, with the reviewer's `handoffRecord` absent from the state.
That historical line predates `took` and `started`; each current answer includes `took` and `started=""` where no next-step worker start was queued.
What the proof stands in for lies outside the completion: the broker is the script's native `nats-server` (in CI, the package's own broker), GitHub is the REST stand-in the issue proofs share (`liveGitHub`, in `internal/daemon/live_issue_proof_test.go`), which this driver starts for the one pull request (no reviews, mergeable, its merge state `clean`, and listed open on the issue's branch for the implementer's completion to read), the origin is a bare git repository of the run's own, the review is the GitHub envelope Envoy relays, Envoy's listener is the package's `noticeListener`, the two Apps' tokens are placeholders, and each pane's provider is a stand-in of the driver's own.
`LATE_COMPLETION_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`), each pane's (`panes/`) and the driver's output;
the run's work directory, the driver binary among it, is under `TMPDIR` too.

## Explicit server and plugin trees

The default invocation keeps the same-tree, in-process daemon and local runtime used by the hosted runner.
An explicit `--server-ref REF` or `--plugins-ref OLD` selects the real-host Job route instead.
These modes need a real `tmux` executable and use an isolated tmux socket, HOME, state directory and workspace under the run's `TMPDIR`.
They do not change the hosted entry in `.github/e2e-scripts.json`.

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

Canonical R/H support uses [completion-rollback.sh](completion-rollback.md), on both hosts, rather than requiring a fresh H pane to register on R.
That driver retains actual H reviewer and merger turns across a coordinated return to R and separately proves idle-H refusal, R-owned replacement and full R-served record/completion/next-start behavior.
The earlier `--server-ref "$R"` runs forced new H launches on R and remain historical fence evidence with their real failures.
The option can still diagnose that unsupported pairing; a refusal is not relabelled a pass.
The tmux rollback explicitly changes both the daemon and the future-launch bundle.
It does not install that bundle automatically or establish whether a selected deployment uses Kubernetes+Claude's `noPluginInstall` branch or R's `!PluginRelaunchable` branch.
R also keeps a fresh registration when it has no plugin pair to relaunch onto.
The actual deployed backend selection and daemon plugin-pair presence govern those branches through the existing rollout qualification.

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

Each daemon and helper build links its own stamp as `github.com/sjawhar/legion/daemon/internal/api.contractOrder`.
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
So an OLD row installs nats-server v2.15.3, the oldest release whose stream delete a following create cannot race, and the reset refuses an older broker.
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
Each selected release builds its native seed API adapter; its seed-source digest hashes the selected base and adapter, not a modern template substituted for OLD.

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
Earlier two-boot receipts stay unchanged and supply no three-boot evidence.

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
go -C packages/daemon test -c -tags=e2e -o "$preflight/daemon.test" ./internal/daemon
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

