# lib/pane-rig.sh

The run every pane proof makes: a Legion daemon under `runtime: tmux`, on a database, a nats-server and a tmux server of the run's own, with a stub Oh My Pi that reports what a pane sees, and the `legion claims` calls that open and stop a pane.
[`pane-environment-tmux.sh`](../pane-environment-tmux.md#pane-environment-tmuxsh), [`pane-user-sudo.sh`](../pane-user-sudo.md#pane-user-sudosh) and [`pane-user-hostile.sh`](../pane-user-hostile.md#pane-user-hostilesh) share the run around their panes here.

```sh
. "$root/scripts/e2e/lib/pane-rig.sh"     # sourced, never run
```

The caller sets `set -euo pipefail` and `root`, the checkout it sources the file from, and then calls the functions below in that order, with `run_end` as the statement after its last check ([`lib/run-verdict.sh`](./run-verdict.md#librun-verdictsh)).
It sources [`lib/rig.sh`](./rig.md#librigsh) and [`lib/transcript.sh`](./transcript.md#libtranscriptsh) itself, so the caller has their bounded waits, ports and process helpers too, and it defines `begin`, `note`, `observed`, `pass`, `refuse` (an input of the caller's, exit 2) and `fail` (the box, or a condition that did not hold, exit 1).
The daemon is started inside a tmux server of the run's own, because what a pane inherits is read from the daemon's own environment and an operator's daemon is often started from a terminal that is itself a tmux pane.
Its own PATH and its `pane_env` PATH both lead with the daemon's launcher directory ([`legion_path`](./rig.md#librigsh)) and are two different strings, so a pane that inherited the daemon's own is read as the failure it is.
Behind that directory both carry the run's links to the real `python3` and `tmux` ([`lib/host-tools.sh`](./host-tools.md#libhost-toolssh)), which `pane_rig_setup` makes while HOME is still the caller's: the daemon, the outer tmux server and the panes run under the run's own HOME, the outer pane starts `python3` by name, and `LEGION_TMUX_PATH` names the first `tmux` on that PATH.

Five inputs a caller may set before the run:

- `pane_rig_legion`

  a `legion` the caller built, with `legiond` beside it, at a path it had to name before the run, which the build check takes in place of building one:
  a deployment whose panes run as a user of their own has that path in its sudo rule, and a binary under this run's own directory could be in no rule written beforehand

- `pane_rig_settings`

  settings of the caller's own, one line each, written into this run's `legion.yaml` at its top level

- `pane_rig_with_project`

  has this run's `legion.yaml` name the run's own project under `projects`, with two Apps under `github_apps`, each a `token_command` that refuses, and no `dispatch_url`.
  The project makes the boot resolve the host's git, jj and gh and run the credential fix-up of the shared clones; with no workflow nothing runs either App's command, writes a pane a gh file or reaches GitHub

- `pane_rig_print_logs`

  prints the end of each of the run's logs when the run does not pass, so the reason reaches the one log that stays on a machine the evidence directory goes with (`pane-user-sudo.sh`'s throwaway container)

- `pane_rig_keep_pgpassword_out`

  gives the daemon no `PGPASSWORD`, so the password of its database is the one its own `~/.pgpass` holds

Each item below names a function, then what it does.

- `pane_rig_setup LABEL SLUG EVIDENCE`

  makes the run's work and evidence directories, lays out what the daemon and its panes read, starts the transcript and takes the `EXIT` trap.
  LABEL begins the run's last line, SLUG names its directories, and EVIDENCE is a fresh directory under `TMPDIR` when it is empty.
  The sockets of the two tmux servers are in a short directory of the run's own under `/tmp` (`mktemp -d /tmp/pane-rig.XXXXXX`), not in `$work`: a unix socket's path holds at most 107 bytes, and a long `TMPDIR` or process number puts `$work` past it.
  The layout is settled here, before anything is built or started, so a caller that writes the daemon's own keys writes them where the daemon reads them

- `pane_rig_prerequisites`

  the tools (`python3`, `jq`, `tmux`, `psql`, `curl`, and `go` unless the run is handed both `legion` and a `nats-server`), `LEGION_E2E_PG_DSN`, which it holds to a loopback server ([`lib/loopback-dsn.sh`](./loopback-dsn.md#libloopback-dsnsh)), and the tmux the daemon runs its panes under.
  Under `bazel test` (`TEST_SRCDIR` set), `LEGION_E2E_PG_DSN` is the server of the target's `postgres` service, which it names in `LEGION_TEST_PG_DSN`.
  `jq` is `scripts/daemon-contract.sh`'s, which the gate's plugin manifests take the daemon API contract from; the rig reads its own JSON with Python.
  The nats-server is `pane_rig_services`' to take or build.
  Every input of the caller's that the run refuses, it refuses here, `LEGION_TEST_BUILD_LEGION` without `LEGION_TEST_BUILD_LEGIOND` among them

- `pane_rig_build`

  builds the `legion` every part of the run uses, and the `legiond` beside it that `legion start` execs, from the checkout, or takes the pair `pane_rig_legion` names and builds nothing, and prints what they were built from ([`lib/built-from.sh`](./built-from.md#libbuilt-fromsh)).
  Where `LEGION_TEST_BUILD_LEGION` and `LEGION_TEST_BUILD_LEGIOND` name a `legion` and a `legiond` (a Bazel target's runfiles, as testbuild's variables of those names do), it copies the two into the run's own `bin` directory, so `legiond` is beside `legion`, builds nothing and prints each one's path and sha256 in place of `built-from.sh`'s lines: a copy of the runfiles holds no VCS state, and Bazel's builds carry no VCS stamp

- `pane_rig_services`

  takes the nats-server `LEGION_E2E_NATS_BIN` names, or else builds the one `packages/envoy` links, the nats-server fork's release, whatever nats-server the host has (`lib/nats-server.sh`'s `require_nats_server`, described under [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh)), starts it on a port of its own and creates the run's own database on the server `LEGION_E2E_PG_DSN` names, so the run writes nothing of the database the caller named

- `pane_rig_daemon [PANE_USER]`

  writes the stub Oh My Pi ([`lib/pane-stub.py`](./pane-stub.md#libpane-stubpy) after the line that names this run's instructions), this run's `legion.yaml` and the daemon's operator bearer, starts the outer tmux server and `legion start` inside it, and waits for the daemon to answer.
  With no PANE_USER it writes the plugin manifests the boot gate reads under the daemon's own `HOME`.
  They stand in for an install, under `.omp/plugins/node_modules/@sjawhar`: `pi-envoy/package.json` holds pi-envoy's name and version, and `pi-legion/package.json` holds pi-legion's name, version and `legion` object, with this checkout's daemon API contract.
  Beside that manifest, each skills directory its `legion.skills` names is made empty, since the gate reads each for the task agents and skills the plugin's own skills name.
  A release ships its skills there, but the stub loads no plugin, so this stand-in ships none, and the gate's load probe asks the stub for the role prompts' names alone.
  With PANE_USER, `runtime.tmux.pane_user` names that user, and every directory the run made above what a pane reads is opened for that user to walk down.
  The gate runs as that user through the operator's sudo rule and reads the manifests of that user's own profile, which the caller installed as that user's own in the same layout (`pane_user_box_provision`), so the run writes none and fails where it finds none.
  `pane_rig_gate_manifest` is the pi-legion manifest the gate reads, from then on

- `pane_rig_reads PATH…` and `pane_rig_ignores_sigterm ISSUE`

  what every pane's stub from then on reads and reports on, and the issue whose stub from then on ignores SIGTERM and the end of its input, so that its shim's kill of the process tree ends that claim's stub at a stop, or the daemon's `kill-pane` once the stop grace is over.
  Both reach the stub through one file every user may read, because under a pane user the stub reads it as that user

- `pane_rig_spawn TREE ISSUE ROLE`

  opens one pane, for the claim on ROLE of ISSUE in TREE, and prints that claim's token.
  A daemon with no workflow holds a tree's lifecycle from the moment its root claim is admitted, so a run's first spawn is the tree's own issue and its architect

- `pane_rig_claim TOKEN`, `pane_rig_pane_pid TOKEN` and `pane_rig_report TOKEN`

  that claim as the daemon serves it, one JSON document; the pid of the process the pane runs in, while that pid is still that process (`incarnation_pid`); and the report that pane's stub wrote, one JSON document.
  The report is what a proof reads a pane by, because under a pane user the daemon's own user can read neither the pane's `/proc` entries nor the files it writes:
  it names the pane's pid, uid, gid, account, `HOME`, `USER`, `LOGNAME`, working directory, argv, issue and role, the names of its environment and never a value, what it could read of the files its own launch named, and what it could read of each path `pane_rig_reads` asked for

- `pane_rig_stop TOKEN` and `pane_rig_close TOKEN`

  that claim's stop, for a claim that is not a tree's root, and the close of the tree whose root claim that is, which is how an operator ends a tree that no workflow issue backs and what ends the root's own pane

- `pane_rig_teardown STATUS`

  what the `EXIT` trap runs, which never fails, since a teardown that did would hide the condition that failed:
  the daemon by its recorded pid and start time (SIGTERM, then SIGKILL only if that same process still runs after the 20-second grace), the daemon's private tmux server and the outer one by their sockets, whose directory it then removes, the port keeper, the nats-server by its process group, and the run's own database dropped.
  Nothing else on the box is signalled, and the work directory of a run that did not pass is kept and named

- `pane_rig_hostile ISSUE`, `pane_rig_hostile_act WORD` and `pane_rig_hostile_said ISSUE NAME`

  the issue whose stub plants what a hostile pane leaves and then acts on helpers of its own user, on its own pi-legion manifest and below the shared clones; the word that tells that loop what to do next (`stop`, `flood`, `stop-fixup`, `kill-probe`, `idle` or `end`, or, for the manifest, `long-version`, `right-contract` or `put-back`, or `clones`); and a record (`planted`, `stopped`, `flooded`, `fixup-stopped`, `probe-killed`, `manifest-<word>`, `clones` or `ended`) it wrote beside its report.
  [`lib/pane-stub.py`](./pane-stub.md#libpane-stubpy) says what each word does

- `pane_rig_listed`, `pane_rig_stop_daemon`, `pane_rig_start_daemon`, `pane_rig_launch_daemon` and `pane_rig_config_check`

  every claim the daemon serves, bounded to a minute; the stop and start of the run's daemon over the same state directory, database and nats-server, and that start with no wait for the daemon to answer, for a caller that reads the boot while it runs; and `legion config check` as the daemon's user on the run's `legion.yaml`.
  The start gives tmux the words `/bin/sh -c` and the command, with each path in single quotes, since tmux runs a command given as one string through the account's login shell when the environment names no `SHELL`, and that shell can refuse `-c`.
  Each start records the daemon's start time with the pid tmux names for it, and the stop and the teardown send each signal through `freeze_if` held to that start and wait on `proc_start`, so a daemon that has ended, or a process that took its pid since, gets no signal
