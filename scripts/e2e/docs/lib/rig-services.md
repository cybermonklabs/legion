# lib/rig-services.sh

[`single-node-acceptance.sh`](../single-node-acceptance.md) and [`lib/tmux-deployment.sh`](tmux-deployment.md) share the Dispatch start, and `single-node-acceptance.sh` and [`claude-backend-tmux.sh`](../claude-backend-tmux.md) the daemon configuration.
Only `single-node-acceptance.sh` starts the PostgreSQL container; `lib/tmux-deployment.sh` starts a `legion-testpg` cluster of its own.
The callers keep their own daemon routes, App routes and Envoy settings.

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
  Each call in an [`until_true`](./rig.md#librigsh) poll records its result in the wait's private file, even if the poll captured the call in a command substitution.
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
  The tmux rigs ([`lib/tmux-deployment.sh`](tmux-deployment.md)) start no container, and run it only so that [`refuse_leftovers`](./leftovers.md) lists the containers an earlier run may have left.
  `rig_on_docker` succeeds for `docker`, fails for `host`, and stops the run through `fail` when no backend was chosen.
  A rig runs `choose_rig_backend` in its prerequisites, never `command -v docker`.

- `session_environment_names` prints the exported names of an Oh My Pi session's own environment that a rig's processes must not inherit: `PI_*`, `OMP_*`, `OMPCODE`, `ENVOY_*`, `DISPATCH_*`, `LEGION_*` but the run's own inputs (`LEGION_E2E_*`, `LEGION_OMP_PATH`), `GH_CONFIG_DIR`, `GH_TOKEN`, `GH_HOST` and `GIT_CONFIG_*`.
  `single-node-acceptance.sh` keeps them in the driver for its proof human's `gh` and starts the daemon without them.

- `start_docker_postgres` starts the run's Postgres as the container `pg_container` names, from the pinned pgvector-textsearch image, with its data on a tmpfs, `--cpus 2 --memory 2g --shm-size 1g` and its password in an `--env-file`, and makes the daemon's database `legion` beside Dispatch's.
  It sets `rig_postgres_creating` before the create and clears it once docker answers an id, which it keeps in `rig_postgres_id`, so a teardown knows a create docker answered no id for; then `pg_url`.
  The container runs on Docker's default bridge network and publishes no host port, so Docker chooses none.
  `pg_url` names the container's address there (`docker inspect`) and Postgres's own port, 5432, which the run's clients, all processes of this machine, dial.
  So the start refuses a `DOCKER_HOST`, or with none set the current Docker context's endpoint, that is not a local socket, and a context whose endpoint it cannot read; it dials that address once before it makes the daemon's database, and fails naming the address where this machine cannot reach it, as with a rootless Docker or one on another machine.

- `pg_dsn DATABASE` prints the URL of one database of the run's Postgres, from `pg_url` and the query `pg_query`.
  Sourcing this file sets `pg_query` to `sslmode=disable`, which `start_postgres` replaces with its socket, and unsets `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`, which libpq would follow in place of the URL.

- `address_answers HOST PORT` succeeds when `HOST:PORT` accepts a TCP connection from this machine within 10 seconds: `start_docker_postgres`'s dial, bounded because a connect to an address nothing routes waits out the kernel's retries, minutes.

- `start_scratch_dispatch BINARY [VAR=VALUE...]` starts a Dispatch built with `-tags testhooks` on a held port, on the run's Postgres, NATS and listener (`listener_host` and `port_listener`, the caller's), trusting `X-Dispatch-User` as a scratch Dispatch does.
  The server gets a scratch home, `rig_path` and each optional assignment, but receives none of `app_key_unsets`; the helper sets `dispatch_base`.

- `scratch_role_service` builds `daemonneeds` from the checkout and serves Envoy's role service to the run's daemon with it ([`daemon_needs_serve`](./rig.md#librigsh)), on the run's NATS server.
  The run's own listener decides about each role, so a message to a role reaches the session that holds it there.
  Call it after the listener answers and before `scratch_legion_config`'s file is read.

- `scratch_legion_config` prints the `legion.yaml` keys every scratch rig's daemon takes: the run's project, port, store, state directory, Oh My Pi, Envoy, NATS with the daemon's service token, and Dispatch with `dispatch_token_broker`, the design gate off, `admission_cap: 1` and `worker_wakes_per_minute: 0`.

- `scratch_pane_env [NAME=VALUE...]` prints the `runtime.tmux.pane_env` block: the run's mark (`LEGION_E2E_RUN`), the four XDG base directories under the state directory, and each `NAME=VALUE` given, each value quoted by `jq`.
