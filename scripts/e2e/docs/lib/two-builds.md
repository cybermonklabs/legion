# lib/two-builds.sh

The harness the live two-builds proofs share:
`dispatch-historical-search-two-builds.sh` and [`dispatch-references-two-builds.sh`](../dispatch-references-two-builds.md), each of which runs the `envoy-dispatch` binary of an older commit beside this checkout's against one PostgreSQL, the way a rolling release serves both at once.
Everything the proofs do before their own cases is here:
the `--base-commit` argument, the sweep of what a pane exports, the teardown, the HTTP call, the prerequisites, the build of both binaries, the reset of the database's `public` schema, the NATS server, the fake Envoy and the start of a server.
Each binary is stamped with its commit; `dispatch-historical-search-two-builds.sh` reads each build's commit back from `/healthz` and from its registry row.
Each proof keeps its own header, its own ports, its own seed and its own cases.

```sh
. "$root/scripts/e2e/lib/two-builds.sh"     # sourced, never run
```

It sources [`lib/rig.sh`](./rig.md#librigsh) and [`lib/run-verdict.sh`](./run-verdict.md#librun-verdictsh) itself, so a proof sources this file alone and gets all three.
Before it does, the caller sets what `lib/rig.sh` asks of it — `root`, `evidence` (empty; `two_builds_build` sets it to the work directory) and `timeout_hook` — defines `note` and `fail`, keeps `check` and `started`, which `cleanup` reads, and sets its three ports.
The proof's last statement is `run_end`, after its last check: `cleanup` prints PASS only for a run that reached it, so a `HUP`, which no trap of the harness catches, reads FAIL.

Each item below names a function, then what it does.

- `two_builds_setup LABEL ARGUMENT…`

  reads the run's `--base-commit` and its `DATABASE_URL`, drops every inherited `DISPATCH_*`, `ENVOY_*`, `NATS_*`, `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`, and arms the teardown.
  LABEL is the run's name in `cleanup`'s last line

- `two_builds_prerequisites REFUSAL [CHECK…]`

  makes these checks, in this order: the required `DATABASE_URL`, the caller's own `--base-commit` refusal REFUSAL, the URL scheme, the tool list, the loopback guard ([`lib/loopback-dsn.sh`](./loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn`, which is why `python3` is in that list and why the guard runs after it), the `--base-commit` resolution into `base_sha`, the three ports and the `vector` extension.
  CHECK, when given, is the proof's own prerequisite, run after the shared ones and before the two notes, so what it notes lands where it did

- `two_builds_head_commit`

  sets `head_sha` to this checkout's commit, and refuses a checkout with uncommitted changes or with untracked files in `packages/envoy`, since the head build would not be that commit's.
  A `git` command that fails refuses the run too.
  A proof calls it from its CHECK

- `two_builds_build NAME HEAD_SOURCE`, `two_builds_reset_database`, `two_builds_fake_envoy`

  make the work directory under `TMPDIR` named for the proof NAME and build both binaries into it, empty the database's `public` schema with [`lib/loopback-dsn.sh`](./loopback-dsn.md#libloopback-dsnsh)'s `empty_public_schema` so the base build migrates it from nothing and this build migrates it forward, and start the harness's fake Envoy listener.
  The build stamps each binary with the commit it is built from (`-ldflags "-X main.buildCommit=<sha>"`): the base with `base_sha`, and the head with HEAD_SOURCE, built from this checkout (which the caller has checked is that commit and clean), or from the base tree again where HEAD_SOURCE is `base_sha`.

- `two_builds_nats`

  starts one NATS server on a port the kernel chose, with the stream `ENVOY_NOTIFICATIONS`, and sets `nats_url`, which `start_server` gives each build.
  Two Dispatch servers on one database tell each other of a document's changes over NATS, so both builds take the same one, as in a rolling release.
  `two_builds_build` builds it from this checkout.

- `two_builds_identity`, `two_builds_hold NAME PORT_VAR`

  sets `agent_token`, `signin_key`, `base_url` and `head_url`: one agent token good against either build, and one sign-in key, since a process with a key of its own is refused registration by the one already live.
  It holds each build's port the caller left empty with `two_builds_hold`, which starts a [`lib/held-port.py`](./held-port.md) keeper (`keep_port`, [`lib/rig.sh`](./rig.md#librigsh)) that holds one listening socket on a port the kernel chose for the whole run and assigns PORT_VAR its number.
  No client socket of the run can take that port, and a restart of the build serves the same one; between two servers the keeper resets each connection to the port, so a poll of a stopped build fails at once, and a poll made before the first server starts waits for it, which `await_start`'s `curl --max-time 2` bounds.
  `two_builds_fake_envoy` does the same for the fake Envoy without a keeper: with `envoy_port` empty the fake binds port 0, and its own line (`fake envoy listener on 127.0.0.1:<port>`) sets `envoy_port` ([`lib/report-port.sh`](./report-port.md)).
  A port the caller set is used as given: `two_builds_prerequisites` refuses it when something answers on it or when it lies inside the machine's ephemeral port range ([`lib/port-range.sh`](./port-range.md)), where a client socket of the run itself can hold it (a gVisor pod's range is 16000–65535)

- `start_server NAME BINARY PORT [VAR=VALUE…]`

  starts one build with the run's own settings as its environment and nothing else of the caller's, so the database password and the agent token are in no process's arguments, taking any extra variable the proof needs: `dispatch-historical-search-two-builds.sh` passes `DISPATCH_DEV_EMBEDDER=1` this way.
  On a port `two_builds_hold` holds, it starts the build through [`lib/rig.sh`](./rig.md#librigsh)'s `start_kept` on a copy of the keeper's socket (`DISPATCH_LISTEN_FD`), and the build binds nothing; otherwise through `start_with_settings`, and the build binds the port itself.
  A build older than `DISPATCH_LISTEN_FD` (legion-envoy-v18.5.0 adopted it) binds a held port itself and fails with "address already in use": give such a `--base-commit` a set port.
  Each build gets the address of the fake in `DISPATCH_TEST_ENVOY_STAND_IN` and in `ENVOY_URL`, and asks at the one of the two that it reads.
  A build that reads `ENVOY_URL` presents `packages/dispatch/e2e/fake-listener-account-token` as its identity at the fake listener, which checks no bearer, as `packages/dispatch/e2e/run-server.sh` does, since such a build with no identity refuses every send before it calls the listener

- `call METHOD PATH [BODY]`, `json_field FIELD`, `cleanup RC`

  the HTTP call as an agent bearer against `target_url`, waiting `call_seconds` (20 here; a proof whose reads take longer sets its own), one string member of a JSON object on stdin, and the teardown the three traps run, which prints the last line through `run_verdict`

- `sign_in LOGIN`

  signs the person LOGIN, an email, in at the dev sign-in route of the build on `target_url` (`GET /auth/_dev/signin`, which `start_server`'s `DISPATCH_DEV_SIGNIN=1` mounts), which records them in `people` as a real sign-in does, and fails when the answer sets no session cookie.
  Every project names a person (its `default_assignee`), and the agent bearer acts for nobody, so `dispatch-historical-search-two-builds.sh` signs its person in and names them as `default_assignee` in the agent's create of its project

Running the proofs at once takes a database each: each resets its own `DATABASE_URL`'s `public` schema, so one database given to two of them leaves each build migrating a schema the other emptied.
Their ports differ, so nothing else collides.
