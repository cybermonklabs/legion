# stage1-skeleton.sh

- `stage1-skeleton.sh`

  `legion start` boots against a local Postgres, serves `/healthz` and `GET /legion/v1/state`, answers `GET /readyz` 200 once it serves, read after `/healthz` at the first boot and again after the restart, since the readiness latch is one-way and the booting process's own, so a daemon that answers `/healthz` while it never latches is what each of the two reads catches;
  answers `legion state` with the 22-row capability report on it (`resource-limits` open under tmux, carrying the `capabilities.decided` line to write;
  `pool-capacity` present, since tmux runs no probe pod; `repository-cache-room` present with `source` `caches`, since tmux runs no repository cache), registers itself in the Go daemon's own legions registry, survives a restart against the same store with its first boot time intact, refuses a wrong Postgres password at once by the host and never by the password, and, as a second daemon behind a proxy that resets its first two connections to that Postgres, opens its store by trying again 1 s and then 2 s later, and serves;
  a second `legion start` of the project, while its daemon serves, waits on the project's hold and does not serve, and boots once the first daemon has stopped, which frees the hold

```sh
bazel test --config=ci //scripts:stage1_skeleton_test
```

Bazel runs the `legion` binary it built, with a declared tmux, the pinned `psql` and a PostgreSQL service of its own.
It does not need a checkout at runtime, a job database, Docker or a host Go compiler.
The host's Python and libpq read the service's URL ([`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)).

The hosted end-to-end workflow also runs `bash scripts/e2e/stage1-skeleton.sh` directly.
A direct run needs a checkout, Go, jq, curl, Python 3, tmux, and `psql` with libpq, the PostgreSQL client library.
It builds `legion` and checks its revision against the checkout.
If tmux on `PATH` is a mise shim, the script resolves the real binary before changing `HOME`.

The daemon supervises its agents under tmux, and it refuses to start without what a launch needs
— tmux on `PATH`, an `operator_token_file`, and an OMP to run
— and before anything else its plugin gate holds the Oh My Pi plugin a pane would load to this daemon's contract (`packages/daemon/internal/daemon/bootgate.go`).
The run supplies all of it: its `legion.yaml` names a 0600 operator token file in the work directory;
`LEGION_OMP_PATH` points at a stub there that answers the gate's load probe (`omp models --extension <probe> --json`) as a pane loading both plugins does
— `LEGION_PLUGIN_LOADED=yes` and, beside it, `LEGION_PLUGIN_LOADED_FROM=file://…/dist/legion.js` inside the `@sjawhar/pi-legion` package the gate read and `LEGION_PLUGIN_ENVOY_INTERFACE=1`, then `LEGION_ENVOY_INTERFACE=1` (one number on both lines, whatever the plugins' own version:
the gate compares the two with each other, never with a constant) and `LEGION_ENVOY_LOADED_FROM=file://…/dist/envoy.js` inside an `@sjawhar/pi-envoy` package;
`LEGION_PROMPT_AGENTS=resolved` and `LEGION_PROMPT_SKILLS=resolved` when the gate asks for the task agents and skills the role prompts name;
and `LEGION_AGENT_MODELS=resolved` when it asks whether those agents' models resolve
— answers `omp --help` with the `--resume-in-cwd` and `--session-id` lines, since the tmux boot gate refuses an Oh My Pi whose help lists no `--resume-in-cwd` (every pane resume carries it)
— and exits 1 on anything else, because this proof launches no agent;
and the daemon runs with `HOME=<work>/home` and no `OMP_PROFILE`/`PI_PROFILE`.
The stub manifests use the real package names and versions.
For the daemon API contract, the Bazel test reads `legion version --contracts`; a direct run reads `scripts/daemon-contract.sh` from the checkout.
The Envoy manifest owns the file the stub says the Envoy plugin loaded from.
The real gate against a real Oh My Pi is proven where a proof installs the plugins (`lib/install-plugin-profile.sh`); this one proves the skeleton.

For a direct run, `LEGION_E2E_PG_DSN` names a PostgreSQL server that checks passwords.
If it is unset, a direct run starts no server of its own and refuses, naming `bazel test //scripts:stage1_skeleton_test` and `LEGION_E2E_PG_DSN`:
a container would publish a port Docker chooses ([A container a test starts publishes no host port that Docker chooses](../../../docs/testing/a-container-a-test-starts-publishes-no-host-port-that-docker-chooses.md#a-container-a-test-starts-publishes-no-host-port-that-docker-chooses)).
The server `legion-testpg` runs in a Legion pod checks no password, so in a pod too the route is the Bazel test.
The Bazel test instead gets `LEGION_TEST_PG_DSN` from its own PostgreSQL service.
The script uses the database that URL names only to connect with `psql` and create or drop a separate database.
Every daemon in that run uses the separate database, including its restart and the daemon behind the proxy.
The URL must name one loopback host (`127.0.0.1`, `localhost` or `::1`) and include a user and password.
The role must be able to create a database and drop it with `FORCE`; the server must enforce password authentication.
The [libpq reader](./lib/loopback-dsn.md#libloopback-dsnpy) resolves the URL parameters before the script creates a database.
If the URL omits the port, the proxy and daemons use `PGPORT` or, if unset, 5432.
The Bazel service is a server for that test alone, but a direct run's server can serve other proofs at the same time, so both paths take a database of their own.

Everything the run takes is its own, so two runs on one box
— a CI job and a devbox session, or two sessions — neither collide nor report each other as a leftover:

- a private work directory (`$TMPDIR/legion-e2e.XXXXXXXX` for a direct run, or under `/tmp` for Bazel to keep Unix socket paths short).
  It holds the configurations, the operator token, the stub, the state documents and the logs.
  A failed run prints the logs before it exits.

- `XDG_STATE_HOME=<work>/xdg` — so the legions registry the run writes is its own, never the box's `~/.local/state/legion/legions.json`.
  The second daemon of the project, which starts while the first serves, runs under `<work>/second-xdg`, a registry of its own: in the first daemon's, the registry would refuse it as already running before its store opened, and it would never reach the project's hold.

- a per-run project key (`E2E` and the sum of the pid and the epoch, modulo 1,000,000), and that key with `R` after it for the daemon behind the proxy, each a Dispatch project key of at most ten characters, which is the one shape the loader takes
  — boots are counted per project, so a fresh key is what makes `boots == 1` true on a store that has served other runs, and the proxied daemon's boot is not counted in it.

- a daemon port the kernel chose, held for the whole run by a keeper ([`lib/rig.sh`](./lib/rig.md#librigsh)'s `keep_port`, [`lib/held-port.py`](./lib/held-port.md#libheld-portpy)):
  `legion.yaml` names it, and each start serves on a copy of the keeper's socket (`LEGION_LISTEN_FD`, `start_kept`), so the restart serves the same port and nothing else can take it in between;
  the proxied daemon and the second daemon of the project each have a port and a keeper of their own, and the proxy a port the kernel chose.

- a database named `legion_e2e_stage1_<pid>_<six hex digits>` on the Postgres server

After each of the main daemon's two healthy starts, the first and the restart, the run checks that the socket the daemon serves on is held by the daemon's and the keeper's processes alone (`held_only_by`:
the socket's inode from the `LISTEN` row of `127.0.0.1:PORT` in `/proc/net/tcp`, its holders from `/proc/*/fd`):
a copy that leaked into the daemon's tmux server, a pane or a `legion` CLI call would keep the port listening after the daemon stops.

After each healthy start the run also reads `GET /readyz` and requires 200, the daemon's own account of having reached serving (the `servingLatch` the boot sets once its runtime is built, its launcher acceptor installed and the goroutine that serves this API begun), over a route that carries no token and reads no database.
It polls that read for 5 seconds, because the daemon sets the latch on a goroutine of its own that starts when the serving goroutine does, so `/healthz` can be answered in the instant before it runs;
a daemon that answers `/healthz` and never latches fails the run all the same.
It is read at the first boot and again after the restart, never at one of them alone:
the latch is one-way and the booting process's own, so every start begins unlatched, and `/healthz` is answered whether or not the latch was set — a daemon that answers `/healthz` while it never latches is the state this read catches, at either boot.

After the first boot, the run also reads `legion state`'s `P0:` line and requires it to carry `P0 bound 3 in force, 3 in legion.yaml; none set while the daemon runs`: `admission_p0_bound: 3` from its `legion.yaml` as the bound in force and in `legion.yaml`, with none set while the daemon runs.
It then runs `legion project set-p0-bound --bound 0 --reason …` and requires exit 1 with the daemon's `400 Bad Request (INVALID_P0_BOUND)` named on stderr, the code the CLI prints beside a coded refusal's status.
Stage 1's daemon has no `dispatch_url`, so it runs no workflow and refuses every valid live change `P0_BOUND_UNAVAILABLE`, and an invalid bound `INVALID_P0_BOUND` first;
this step proves the configured bound and the floor of 1 on the real binary, so it reads neither the counts the `P0:` line gives before the bound nor the words of the refusal.

The script stops its daemons and proxy before it drops its database.
A successful run leaves no database behind; if the drop fails, the proof fails.
On any other exit, cleanup stops the run's processes and attempts the drop if the run created the database.
A failed run prints each log of `<work>/logs` that holds anything: the three daemons' (`daemon.log`, `retry_daemon.log`, `second_daemon.log`), the proxy's and the keepers'.

## How it fails

The wrong-password probe requires PostgreSQL error code `28P01`, not only a refusal that names the server.

Every step is fatal and names its reason:
a keeper that never held a port, a wrong password the daemon does not refuse, a refusal that does not name its host or that prints the password, a proxy that exits or holds no port, a first tmux that is a script or mise itself while neither `mise which tmux` nor `PATH` names a real tmux (`real_bin_path` refuses), a daemon that exits before it answers `/healthz` (the run stops at once and names the daemon's exit status; a daemon behind the proxy that exits at the first reset, as one that opens its store once does, stops it there), a `/healthz` that never answers (each poll times out after 2 s:
the kept port queues a request no daemon accepts), a `/readyz` that answers anything but 200 at either boot, behind the proxy or from the second daemon of the project (the failure names the status it got and the body with it, which says whether the daemon called itself starting or stopping), a daemon behind the proxy whose log does not hold exactly its two waits to open the store, attempt `1/10` with `retryIn` `1s` and `2/10` with `2s`, a socket held by any process but the daemon and its keeper, a state document that is not boot 1 with cap 4 and no issues, a `P0:` line that does not report 3 in force and in `legion.yaml` with none set while the daemon runs, a `legion project set-p0-bound --bound 0` that does not exit 1 with the daemon's `400 Bad Request (INVALID_P0_BOUND)` named on stderr, a registry without exactly one entry for this run, a `firstBootAt` that moved across the restart,
a second daemon of the project whose log holds no wait of the boot probe `project lock` naming the first daemon's pid within 30 s, that exits or answers `/healthz` while the first serves, or whose log holds no line that it took the project's hold within 30 s of the first daemon's stop, a state document of the second daemon that is not the project's third boot, a daemon that ignored a stop (SIGKILLed on the way out) or exited non-zero on one.
`stop_daemon` reads and judges the exit status, because `daemon.Run` returns 0 on a cancelled context — a non-zero status there is a defect, not a stop.

The "never the password" assertion is written `grep -q … && exit 1`, not `! grep -q …`:
`set -e` ignores a negated pipeline (shellcheck SC2251), so the negated form could never fail the run.

## In CI

The `test-x86_64` job in `.github/workflows/ci.yaml` runs the Bazel test with Bazel's own PostgreSQL service, which requires passwords over TCP.
The separate `.github/workflows/e2e.yaml` workflow invokes the script directly with its job's PostgreSQL server.
The workflow's PostgreSQL service also requires passwords over TCP.
That workflow supplies tmux and Go for the direct run, and its runner supplies `psql` and libpq.
