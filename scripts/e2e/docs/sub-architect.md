# sub-architect.sh

The live proof checks that an admitted child gets its own architect.
The driver runs the daemon that `legion start` boots against PostgreSQL and a JetStream broker.
It plays each agent session over the daemon's HTTP routes and worker stream.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/sub-architect.sh     # → "sub architect e2e: PASS in <n>s", exit 0
```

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
| `proof` | the eight steps below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver seeds T in planning with its design gate approved, a slot and an unfinished architect launch.
T and its children share an admission cap of six.
The stand-in stores a `legion` label on each child and a task in the parent's selected plan that binds the child.
It publishes each status change to `ENVOY_NOTIFICATIONS` after recording it at the revision its issue row and history serve.
The driver's backlog events name either a person or the verified session of the child's managing architect.

The driver reads the issue's phase, generation, slot and architect in `GET /legion/v1/state`.
The API returns `503 state changed while reading` if each of its three attempts overlaps a state version change.
The driver logs that response and retries the read.
Each attempt uses the same request deadline, which the driver caps at the proof wrapper's deadline.
It checks session files and budgets through the operator claim listing, notice routing through the listener stand-in, and launches through the fake runtime.
It reads the daemon's record to check a grandchild's parent.
Each new child that starts holds a slot and its own architect in the `admitted` phase with Dispatch status `in_progress`.
The fake runtime must launch that architect on the child's own issue, in T's tree, in the architect role.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `release` | T's architect moves C and S from triage to todo. The driver waits for the daemon's receipt of each event, then registers and readies C's architect. | Both children get their own slots and architects. C's `catch-up` names only C, its current generation and the architect's launch on its own topic. The publication log matches the notice, and T's architect receives C's admission notice with the ownership text. |
| `grandchild` | C's architect moves G from triage to todo. | G starts with its own architect and is recorded under C in T's tree. Only C's architect receives G's admission notice, and the daemon logs that recipient. |
| `ownership` | A person parks S in backlog. C's managing architect parks G in backlog. | Both issues leave the workflow at phase `done`, status `backlog`, with no slot. The daemon sends no status write back. |
| `todo` | A person moves D to todo under T. The driver registers and readies D's architect. | D starts with its own architect. Its `catch-up` names only D and its current generation and launch. |
| `blocker` | A person moves E to todo with an open `blocked_by` link to B. The person closes B, and Dispatch sends a dependency wake for E. | The daemon's state lists E in its admission line with exactly B as its blocker. For three seconds E keeps that blocker and has no slot, architect entry or launch. After B closes, E starts with its own architect, appears among the slot holders and is no longer shown as blocked. T's architect receives E's admission notice. |
| `failure` | C's planner receives its selected task. The runtime refuses C's architect's relaunches and then cannot find the planner's saved transcript. The replacement planner receives the same task. The driver advances the clock past the end of the hour of the architect's failed launches and fires its held launch. | After the launch failure limit, the architect stays launching with its session and file kept and its launch held for the hour. T's architect alone receives one `worker-died` that says the architect's launches keep failing. The planner starts a fresh session. Its `session-lost` waits while C's architect, which still holds the role, waits for its launch. The architect launches only when the hold ends, once, with its original session and file, and its launch failures clear when it is ready. Its new `catch-up` names C and G on C's topic alone, and the planner's `session-lost` then reaches C's topic alone. |
| `terminal-retry` | A prompt-size refusal leaves C's architect failed. The driver also loses the planner's saved transcript and waits for the retry after its replacement takes the task. | T's architect alone receives the terminal `worker-died` and the planner's `session-lost`. The daemon resumes C's architect once on its saved session and file with fresh budgets. The replacement planner keeps its task turn. |
| `rerun` | T's architect parks D in backlog, then returns it to todo from the same session. The driver registers and readies the resumed architect. | D leaves the workflow and releases its slot. The daemon releases the architect's exact process once and keeps its session and file. It resumes them once after D is admitted in a later generation. Its `catch-up` names D and the new generation and launch. |

The fixture uses `liveDispatch` for issue reads, admission and lifecycle history, a proof-local handler for C's selected planning task, and `noticeListener` for notice delivery.
The planning handler answers each launch's binding, eligibility read, retirement and execution report.
It binds a new launch only as the next number after a retired one, and fails the test on any other new number.
Dispatch also takes a later number when the numbers between are sealed; the daemon seals none, so the handler does not model seals.
It accepts an execution report only with the team and binding of a launch that it bound.
When the failure step ends the planner's first process, the daemon queues that launch's report.
The outbox sends the report later, so a run that ends quickly can end before it arrives.
The status events model writes Dispatch has accepted.
The proof exercises how the daemon acts on those events.
The runtime stands in for agent processes and refuses the resumes named by the two failure steps.
The clock starts an hour behind wall time. The driver advances it past the end of the held launch. The terminal retry uses the daemon's normal backoff.
The daemon's configuration, store, migrations, claim supervision, HTTP routes, JetStream intake and outbox run as usual.

`SUB_ARCHITECT_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, or `/tmp` when it is unset, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, which the driver writes through `LEGION_E2E_DAEMON_LOG`, and the driver's output.
