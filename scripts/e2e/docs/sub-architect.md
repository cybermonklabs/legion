# sub-architect.sh

- `sub-architect.sh`

  every child that starts runs under an architect of its own (dispatch://INFRA-3915), driven through the whole daemon `legion start` boots, over a PostgreSQL the caller names and a `nats-server` of the run's own, with each claim the proof needs played over the daemon's own HTTP routes and worker stream:
  a child's first phase starts its architect beside its planner, whether an architect or a person moves it to todo in Dispatch, or a person closes its last blocker;
  at ready, that architect gets a `catch-up` on its own topic, and a grandchild's `child-status` reaches its nearest architect rather than the root's architect;
  when a person parks a grandchild, it frees its own slot without changing the sibling or the root;
  when its claim fails because its launches ran out, the root's architect is told in a `worker-died` and hears the child's next notice too.
  The driver requires no early relaunch and advances the daemon's clock by one hour to wall time before the child's next phase start.
  That phase start retries the claim in the same session with fresh budgets, but does not clear hourly failure history.
  A person's Dispatch move to `backlog` suspends the child's architect; the person's subsequent `todo` resumes the same session.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/sub-architect.sh     # → "sub architect e2e: PASS in <n>s", exit 0
```

dispatch://INFRA-3915's live proof that every child that starts runs under an architect of its own.
Runs on any Linux host with `go`, `awk` and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no agent — so a Legion pod, CI and a devbox all run it.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the script starts none.
The DSN's host must be loopback: `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The broker is the run's own: the `nats-server` `LEGION_E2E_NATS_BIN` names, or the `v2.15.4` that `packages/envoy` pins, which the script builds into a directory of its own, started with JetStream on a port the kernel picks for it (`-p -1`, read back from its log) and stopped on any exit.
The four checks below are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s, the run `child-adoption.sh` makes too.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or built |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestEveryChildThatStartsRunsUnderItsOwnArchitectLive` (`internal/daemon/sub_architect_live_test.go`, `-tags e2e`) |
| `proof` | the seven steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver boots the whole daemon through `run`, the function `legion start` calls, over that PostgreSQL and that broker, with an admission cap of 6, a slot for the root and one for each of the five children the proof starts, and seeds one live tree:
T, in planning with its design gate approved and its architect's launch unfinished, which the boot relaunches and the driver registers over the daemon's own worker stream and routes.
Every child is recorded by the daemon from its own Dispatch envelopes on the `ENVOY_NOTIFICATIONS` stream.
The driver registers and readies each claim on the daemon's worker stream and HTTP routes, and completes work through those routes.
Each architect's todo and each person's move of a child reaches the real Dispatch consumer as an `issue.updated` envelope with `status_rights: true`, under the writer's identity.
A step reads `GET /legion/v1/state` for each issue's phase, generation, slot and `architect` entry;
the operator's claim listing for a claim's state, session and budgets;
the notices the listener stand-in took on each architect's role topic, decoded as the daemon wrote them;
the launches the fake runtime was asked for;
the daemon's own `outbox notice published` lines;
and, for an issue's recorded parent, which no route shows, the daemon's own record of it.
Each child read back as started is in `planning` in T on a slot of its own with its planner's claim and an `architect` entry, and the fake runtime was asked to launch that architect.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `release` | the architect of T moves C and S from triage to todo in Dispatch, then C's architect registers and reports ready | C and S start with their own architects; C alone appears in its architect's `catch-up`, with the current generation and launch; only T's architect receives the notice that C started and its own architect now owns the work |
| `grandchild` | C's architect moves its triage child G to todo in Dispatch | G starts with its own architect and is recorded under C in T's tree; the `child-status` notice goes to C's architect, not T's |
| `ownership` | C's architect's unmarked backlog event on T, then a person's authorized move of G to backlog | the daemon restores T's status; G leaves the workflow at `done`, in backlog, with no slot; S and T keep their phases, statuses and generations |
| `todo` | D moved to todo under T by a person, as an `issue.updated` envelope; then D's architect registered and readied | D started with its own architect; a `catch-up` on D's architect topic at that architect's launch and D's generation, with no gate and the issues `[D]` |
| `blocker` | B, an issue outside the tree with no Legion label, in progress by envelope; E moved to todo under T by a person, `blocked_by` B; then B closed by a person | E `admitted`, its `why` `blocked` with a reason that names B; then, over three seconds, E still `admitted` with no `architect` entry and no launch of one; once B is done, E started with its own architect, and a `child-status` on T's architect topic whose reason begins `E starts planning under T: every issue it waited on (B) is done` |
| `failure` | C's planner registered and readied, taking its task; C's architect's process ended (its shim's connection closed and the fake runtime's report of it `gone`) with every relaunch of it refused; then C's planner's process ended, its session file found in no store at the relaunch; then the fresh planner registered and readied; then the daemon's clock advanced by one hour before the planner's `POST /legion/v1/handoff/complete` naming its own `plan` record; then C's relaunched architect registered on its session | C's architect `failed`, with its session and its session file kept and its launch failures at the launch failure limit; a `worker-died` about the architect on T's architect topic whose reason begins `C's own architect failed`, and none on C's; a launch of the planner after its end, and its `session-lost` on T's architect topic whose reason begins `The planner of C lost the session it recorded`, and none on C's; no launch of C's architect before the clock advance, the claim still `failed`; after the completion, C in `implementing`, the fake runtime asked for one launch of C's architect, a resume from its own session file, and the claim no longer `failed`, on the same session with every budget at zero; and its relaunch's `catch-up` on C's architect topic alone at C's generation, with no gate and the issues `[C, G]` |
| `rerun` | a person moves D to backlog and then to todo in Dispatch; D's architect registers on its resumed session | backlog frees D's slot and suspends its architect once, keeping its session and session file; todo starts D planning at a later generation with exactly one architect resume from that file and a fresh `catch-up` naming D |

What the proof stands in for lies outside the change:
the broker is a native `nats-server`;
Dispatch is the board the whole-daemon drivers share (`liveDispatch`, in `internal/daemon/dispatch_board_test.go`), fronted by the driver's own `linkedDispatch`, which adds to each read of an issue the `blocked_by` links the driver's last event of it carried, since the daemon prepares a todo event of an unrecorded issue from Dispatch's own view of it;
Envoy's listener is the package's `noticeListener`;
GitHub knows each repository's default branch and takes each issue branch the workflow creates;
the two Apps' tokens are placeholders;
and no agent runs: each claim is launched by the package's fake runtime, whose resumes of a claim the `failure` step names are refused with the error the step gives.
The daemon's clock uses the `hourClock` fixture and starts one hour behind wall time.
After the failed-state and no-early-relaunch assertions, the driver advances it to wall time before the planner completes.
This moves the recorded failures outside the hourly window without deleting them.
The workflow stamps outbox rows with this clock, but the outbox uses wall time, so the next phase's rows stay due.
No timer fires on its own, so a claim the driver does not play stays launching.
T, its gate, its slot and its architect's unfinished launch are seeded through the store, as every daemon test seeds its fixture.
The configuration load, the store and its migrations, the HTTP API, the claim supervision, `openWorkflow`, the JetStream consumers and the outbox lanes are the real ones.
`SUB_ARCHITECT_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`, and the driver's output.
