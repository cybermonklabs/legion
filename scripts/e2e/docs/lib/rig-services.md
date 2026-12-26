# lib/rig-services.sh

[`single-node-acceptance.sh`](../single-node-acceptance.md) and [`lib/tmux-deployment.sh`](tmux-deployment.md) share the PostgreSQL container and Dispatch starts.
The callers keep their own daemon routes, App routes and Envoy settings.

- `rig_service_wait`, 300: the seconds a container started here is given to serve, since a loaded docker daemon takes minutes to start one.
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
  It relays HUP, INT and TERM to the client group before the calling shell runs its own signal trap.
  A signal to the outer shell alone can wait for a short command substitution.
  It reports a client it could not reap without waiting past the bound.
  It passes an inherited terminal descriptor, but does not give Docker a controlling terminal for `/dev/tty`.
  The synchronous Docker-backed Dispatch dump in `visible-world.ts` uses only the status, since it reports unknown on any failure and never treats failed output as a result.
  `tools/rigdocker`'s test parses every shell file the rigs source or run, and fails on each Docker call shape the rigs use that does not go through it.
  A word whose value starts with docker (any path, whatever flags follow, held in a variable the rig's own shell assigns or that a judged file exports with `export`, `declare -x` or `X=… cmd`) anywhere in a command is a finding, unless the command is `rig_docker`, the skill-scenario rig's `docker_call`, a lookup (`command -v`, `command -V`, `type`, `which`, or `hash` without `-p`) or one that never runs its arguments (`printf`, `echo`, `read`, `unset`, `[`, `test`, `note`, `fail`); every other command, a launcher, a wrapper or an unknown function, is taken to run them.
  A function that gives one of those last names a body that runs anything but those commands, `exit` and `return` is a finding, and so is `hash -p` with docker as its own word, which makes a name run a path as an alias does.
  Text a shell named `sh` or `bash` runs is judged as shell: a `sh -c`, `eval` or `trap` string, an alias, a heredoc or here string, a pipe or process substitution into such a shell, and a command line in one word that names docker.
  It also fails when it cannot read `rig.sh`, one of the four entry rigs, or a file a rig sources or runs.
  It does not see five shapes that no rig uses:

  - docker after the first field of a variable's value, run as a command (`X="timeout 5 docker"; $X ps`) or as shell text (`cmd='timeout 5 docker ps'; eval "$cmd"`, and the same in `bash -c "$cmd"` or `trap "$cmd" EXIT`);

  - an escaped expansion in double-quoted text that a shell expands when it runs the text: `eval "\"\$d\" ps"`, `trap "\$d rm -f x" EXIT`, or `\$d ps` in an unquoted heredoc fed to `bash`;

  - a script fed on stdin or through `<(…)` to a shell named by a variable or by a name other than `sh` and `bash`: `"$BASH" <<<'docker ps'`, `printf '%s\n' 'docker ps' | "$BASH"`, `dash <<<'docker ps'`;

  - a setting passed as a word, which the child's shell holds: `env DK=docker bash child.sh` or `start_with_settings x DK=docker -- bash child.sh`, where `child.sh` runs `"$DK" ps`;

  - a name it trusts, given a new meaning: an alias that makes `note` or `echo` run `eval`, `hash -p/usr/bin/docker note` with the path joined to the flag or `hash -p ./wrapper.sh note` that points a never-runs name at a script that runs docker, a function that shadows `type`, `which`, `command` or `hash`, `rig_docker` defined outside `rig-services.sh`, or `docker_call` redefined in the skill-scenario rig.

  It cannot see what exists only at run time: a docker program built from pieces (`d=dock; d+=er`), printed by a command other than the PATH lookups, read from a file, or brought in by the environment the rig starts with; a name computed at run time (`${!name}`, `declare -n`); text `eval` runs that the rig computes; and a script the rig writes and then runs.
  It follows a script a rig runs only where the command's own words spell its path (`bash "$root/scripts/e2e/x.sh"`), not one named through a variable or inside a shell string.

- `rig_psql [-i] DATABASE PSQL_ARG...` runs `psql PSQL_ARG...` on the run's database `DATABASE`: in the Postgres container through `rig_docker`, with `-i` handing it stdin, or on `pg_url` where the run chose host services.
  It is the one place a rig's query branches on `rig_backend`.

- `docker_daemon SECONDS` succeeds only when `docker version` exits successfully with a complete, nonempty server version within `SECONDS`.
  A client on `PATH` alone does not qualify.
  An incomplete or failed probe means Docker is unavailable to the run, not that the daemon is absent.
  A version probe ends at its bound even when a wrapper leaves a child holding its output open.
  The controller test preflight uses the same bounded adapter and refuses output whose writer is still open when the bound ends.

- `choose_rig_backend` asks `docker_daemon` once, within `rig_docker_wait`, and sets `rig_backend` to `docker` or `host`.
  Every later step reads `rig_backend`, never the daemon: a daemon that starts answering after the run chose host services, or stops after it chose containers, does not move the run's queries or cleanup to services it never started.
  `rig_on_docker` succeeds for `docker`, fails for `host`, and stops the run through `fail` when no backend was chosen.
  The rigs that choose between containers and host services run `choose_rig_backend` in their prerequisites, never `command -v docker`.

- `session_environment_names` prints the exported names of an Oh My Pi session's own environment that a rig's processes must not inherit: `PI_*`, `OMP_*`, `OMPCODE`, `ENVOY_*`, `DISPATCH_*`, `LEGION_*` but the run's own inputs (`LEGION_E2E_*`, `LEGION_OMP_PATH`), `GH_CONFIG_DIR`, `GH_TOKEN`, `GH_HOST` and `GIT_CONFIG_*`.
  `single-node-acceptance.sh` keeps them in the driver for its proof human's `gh` and starts the daemon without them.

- `start_docker_postgres` starts the run's Postgres as the container `pg_container` names, the pg_textsearch image CI's Postgres services run, with its data on a tmpfs, `--cpus 2 --memory 2g --shm-size 1g` and its password in an `--env-file`, and makes the daemon's database `legion` beside Dispatch's.
  It sets `rig_postgres_creating` before the create and clears it once docker answers an id, which it keeps in `rig_postgres_id`, so a teardown knows a create docker answered no id for; then `port_pg` and `pg_url`.

- `start_scratch_dispatch BINARY [VAR=VALUE...]` starts a Dispatch built with `-tags testhooks` on a held port, on the run's Postgres, NATS and listener (`listener_host` and `port_listener`, the caller's), trusting `X-Dispatch-User` as a scratch Dispatch does.
  The server gets a scratch home, `rig_path` and each optional assignment, but receives none of `app_key_unsets`; the helper sets `dispatch_base`.

- `scratch_legion_config` prints the `legion.yaml` keys every scratch rig's daemon takes: the run's project, port, store, state directory, Oh My Pi, Envoy, NATS and Dispatch with `dispatch_token_broker`, the design gate off, `admission_cap: 1` and `worker_wakes_per_minute: 0`.

- `scratch_pane_env [NAME=VALUE...]` prints the `runtime.tmux.pane_env` block: the run's mark (`LEGION_E2E_RUN`), the four XDG base directories under the state directory, and each `NAME=VALUE` given, each value quoted by `jq`.
