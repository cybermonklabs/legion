# lib/rig.sh

The host-side helpers a stage proof sources for its rig: the pinned Bun, bounded waits, ports, the processes the run starts, and their teardown.
Stage 1 and the Claude Code backend proof source it, as do the docs site's broker and operator-walkthrough recorders and pi-legion's skill-scenario rig.
Some call sites that [`lib/loopback-dsn.py`](./loopback-dsn.md#libloopback-dsnpy) lists source it for [`lib/loopback-dsn.sh`](./loopback-dsn.md#libloopback-dsnsh)'s helpers, which this file sources for them.
[`lib/loopback-dsn.sh`](./loopback-dsn.md#libloopback-dsnsh) says which call sites have those helpers through this file, which source them on their own, and which have them through [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh).

```sh
case ${BASH_SOURCE[0]} in */*) e2e_script_dir=${BASH_SOURCE[0]%/*} ;; *) e2e_script_dir=. ;; esac
. "$e2e_script_dir/lib/rig.sh" # from a driver in scripts/e2e
```

The caller sets `root` (the checkout), `work` (the run's scratch directory), `evidence` (each service started by `start_process` logs to `$evidence/logs/<name>.log`) and `timeout_hook` (empty, or a function a timed-out wait runs before it fails), and defines `note` and `fail`, which exits.
A caller that sweeps, or checks that no process of its run remains, also exports `LEGION_E2E_RUN=$work` once its transcript runs, names it in every start that gives its program exactly the settings it names (`env -i`, a `--setting` list, `start_with_settings`), and gives it to every pane of a tmux daemon it starts (`runtime.tmux.pane_env`, since a pane inherits no `LEGION_*` name of the daemon's): the processes that carry that mark are the run's ([`marked_processes`](./process-tree.md#libprocess-treesh)), and no process that only works under `$work` or names it on its command line is.
Stage 1 calls `real_bin_path`, `keep_port`, `start_kept` and `held_only_by`.

The rigs' [Docker check](./rig-services.md#librig-servicessh) sees only commands that execute with the refusal program first on their search path and visible in their mount namespace.
Run the rig branch you change.
Use `rig_docker` to run a Docker command after choosing that backend.

Each item below names a function, then what it does.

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

- `start_process NAME CMD…`

  starts CMD in the background, appending to NAME's log, and sets `NAME_pid`, the leader of a process group of its own (monitor mode), with its start recorded (`record_start`).
  A service that has already exited when its start is read, or is a zombie, is recorded `gone`, so `stop_pid` and `signal_group` send it nothing and say nothing, and `start_process` still succeeds, so a driver's `set -e` never ends the run there with no line saying why: `await_start` names the service's log.
  A `setsid` in front of CMD would fork, since the job already leads its group, and leave `NAME_pid` a `setsid` that exits at once.

- `start_with_settings NAME NAME=value… -- CMD…`

  starts CMD as the service NAME through `start_process`, with exactly the settings it names as its environment and nothing else of the caller's, so a password, a token or a key is in no process's `/proc/<pid>/cmdline`, which every user of the machine reads for as long as the process runs.
  `start_process` runs `exec_with_env` (`packages/envoy/scripts/lib/exec-env.sh`) in the subshell it forks, so the settings are that function's arguments, which no `/proc/<pid>/cmdline` holds, and `exec_with_env` exports them and execs CMD in place: `NAME_pid` is CMD's own pid.
  PATH is not given for free: a CMD that needs one names it among the settings.
  `exec_with_env` refuses a setting that is no `NAME=value` with `NAME` a variable's name, naming its place among the settings and never its text, and runs nothing.
  A tree that holds no `exec-env.sh` fails the first start that needs it, naming the file; the rig reads it at that start and not when it is sourced, so a caller from a tree of scripts/e2e alone still has every other helper

- `read_exec_env`

  sources `exec-env.sh` once.
  The starts above call it; a script that starts one of its own through `exec_with_env`, as `envoy-session-states.sh` does for its `dispatch` command and for Claude Code, calls it first

- `read_entry_fields`

  sets `entry_fields`, the jq definitions of Dispatch's lines in `packages/dispatch/e2e/acceptance/dispatch-lines.jq`, once: `line_fields` reads a line in any form a build writes, and `json_line_fields` reads the one JSON form this tree's own server writes, with a `message` and a `severity` for each.
  It reads that file, and sources nothing of the acceptance drivers.
  The readers below call it at their first read, not when the rig is sourced, so a caller from a tree of scripts/e2e alone still has every other helper.
  A caller whose first read is a poll calls it first, as `plan-pointer-drive.sh` does: `await_start` and `until_true` discard a poll's output, the failure that names `dispatch-lines.jq` among it

- `setting_flags NAME=value…`

  sets the array `setting_flags` to `--setting NAME=value` for each, for a caller that keeps its settings in an array of its own, as `start_held dispatch dispatch_port DISPATCH_LISTEN_FD "${setting_flags[@]}" -- CMD` takes them.
  The array lives in the caller's shell, so a value is never a word of any command line

- `start_held NAME PORT_VAR FD_ENV [--setting K=V]… [--env K=V]… -- CMD…`

  starts CMD as the service NAME through [`lib/held-port.py`](./held-port.md#libheld-portpy) `exec`:
  a socket listening on a port the kernel chose, held from that choice until CMD serves on it, handed over as descriptor 3 with `FD_ENV=3`;
  `{port}` in an `--env` value or in CMD is its port.
  It waits, bounded, for the helper's port file and sets PORT_VAR before CMD runs; `NAME_pid` is CMD's own pid.
  Each `--setting K=V` is CMD's environment and nothing else's: the helper runs with exactly the settings (`exec_with_env`) and hands CMD the names it is given with `--pass`, so each value is in the environment of the helper and of CMD and in no process's arguments, and the names alone are.
  A start that names one needs no `env -i` of its own, and a CMD that keeps a program on PATH names PATH among them.
  A `--setting` word that is no `K=V` with `K` a variable's name (`exec_env_entry`, the test `exec_with_env` holds a setting to) is refused, naming the caller, the service and its place among the settings, and never the word or any part of it, which may hold a secret.
  With settings, the helper's interpreter is the absolute path `python3` on the caller's `PATH` reports as `sys.executable`, read before `exec_with_env` clears the environment, since a version manager's shim of `python3` reads `HOME`, and the settings give the service a `HOME` of its own, such as `/nonexistent`.
  Each `--env K=V` is an argument of `held-port.py`, for a value that holds the port, and so is on a command line: no secret goes there

- `keep_port NAME PORT_VAR`

  starts the keeper NAME (`held-port.py keep`), which holds one socket on a port the kernel chose for the whole run, and sets PORT_VAR once it hands out copies.
  Its unix socket is in a short directory of its own under `/tmp` (`mktemp -d /tmp/rig-keep.XXXXXX`), which `rig_keeper_socket[NAME]` names, not in `$work`: a unix socket's path holds at most 107 bytes, and a long `TMPDIR` puts `$work` past it.
  The caller's cleanup stops it (`NAME_pid`), and the keeper removes its socket's directory as it stops (`--remove-socket-dir`).
  A configuration can name the port before its service starts, and a restart cannot lose it.
  Before its first server starts, a connection to the port waits for that server; between two servers the keeper resets each connection, so a poll of a stopped server fails at once

- `start_kept NAME KEEPER FD_ENV [--setting K=V]… [--env K=V]… -- CMD…`

  starts CMD as `start_held` does, with the same settings, on a copy of the socket the keeper KEEPER holds (`exec --from`)

- `report_port LOG PATTERN` (in [`lib/report-port.sh`](./report-port.md#libreport-portsh), which this rig sources)

  prints the port a process that bound port 0 itself reported:
  the digits right after the first match of the extended regex PATTERN in LOG (`'Listening for client connections on [^ ]*:'` for `nats-server -p -1`).
  It fails while no line matches, so it is also the poll that waits for one

- `dispatch_listening_port LOG`

  prints the port of Dispatch's listening line in LOG, whose `addr` is `127.0.0.1:<port>`, read through `line_fields` in any form a Dispatch server writes it: the JSON object this tree's server writes, or slog's text line or JSON object of an older build that `DISPATCH_E2E_SERVER_BIN` or another checkout runs.
  It fails while no line matches, so it is also the poll that waits for one; a JSON line still being written gives no fields

- `dispatch_log_lines LOG MESSAGE [KEY=VALUE]…` and `dispatch_log_level_lines LOG LEVEL [KEY=VALUE]…`

  print each line of Dispatch's log LOG whose `message` is MESSAGE, or whose `severity` is LEVEL (DEBUG, INFO, WARNING or ERROR), and whose field KEY holds VALUE for each KEY=VALUE, a string field as its text and any other as its JSON.
  A drive that reads them runs this checkout's own Dispatch, so they read its lines through `json_line_fields` and pass any other line over, a line of slog's text or JSON among them

- `report_address LOG PATTERN`

  prints the address a process that bound port 0 itself reported, as `HOST:PORT`:
  the word right after the first match of the extended regex PATTERN in LOG, which ends at the space before it (`'Listening for client connections on '` for natsd, whose host is a loopback address it claimed, never 127.0.0.1 on Linux).
  It fails while no line matches, so it is also the poll that waits for one

- `port_answers PORT`

  succeeds when something accepts a connection on `127.0.0.1:PORT`, through bash's own `/dev/tcp`.
  It is how a proof refuses a port of its own that is already answering, before it starts anything.
  It asks a different question from `listening_holders` below, which reads who holds a socket that is already listening

- `listening_holders PORT [HOST]`

  prints the pid of every process holding the one socket listening on `HOST:PORT`, one per line in numeric order.
  HOST defaults to `127.0.0.1` (`held-port.py`'s default host, `port_answers`' address) and must be dotted `127.a.b.c` with decimal octets in `0..255`.
  It reads the socket's inode from the `LISTEN` row of `/proc/net/tcp` whose local address is exactly `HOST:PORT`, and its holders from `/proc/*/fd`.
  A socket on the same port of another address is none of it:
  the kernel's bind of port 0 on `127.0.0.1` hands out a port that another process already listens on at another loopback address, as a Go test on a devbox did on `127.162.56.110`, and a count of every `LISTEN` row with that port read two sockets and failed.
  The table writes an address in the host's byte order, so `127.0.0.1` is `0100007F` on a little-endian host, where `7F000001` is `1.0.0.127`, an address a socket can hold too (`IP_FREEBIND`): each call reads the byte order with `od` and takes the one spelling, and exits 2 when `od` does not tell it.
  The shell's glob hands every `/proc/<pid>/fd` to `find` on stdin, never as its arguments, which past ARG_MAX (about 80,000 processes) could not start, and the empty answer read as no holder.
  An fd directory this user may not read, or whose process ended during the walk, is none of the answer; any other complaint of the walk's prints and fails with 2.
  It fails with 1 when no socket, or more than one, listens on `HOST:PORT`.
  It fails with 2, saying why, when HOST is invalid, `/proc/net/tcp` cannot be read, the byte order cannot be determined, or the proc root lists no process's fd directory

- `held_only_by PORT PID…`

  succeeds when the holders of the socket listening on `127.0.0.1:PORT` are exactly the PIDs given; otherwise it prints each holder's pid and command line and fails.
  Stage 1 runs it after each daemon start with the daemon and its keeper

- `await_start NAME PID SECONDS WHAT CMD…`

  waits, bounded, for CMD to succeed while PID lives, and fails naming NAME's log the moment PID exits

- `daemon_needs_serve PROGRAM DIR [-nats URL] [-envoy URL -envoy-token-file FILE] PROJECT...`

  starts PROGRAM, a build of `packages/daemon/internal/daemonneeds/cmd/daemonneeds`, as the service `daemon_needs`, and waits until it serves what every daemon needs before it starts: NATS with Envoy's stream, the role service, a Dispatch that lists no issue, the secrets broker, and a GitHub with the two Apps and the repository `example/widgets`.
  Dispatch names that repository for every issue, so the launch of a claim has one to check out.
  The caller appends `DIR/PROJECT.yaml` to that project's `legion.yaml`, and starts the daemon with the `NAME=VALUE` entries of `daemon_needs_environment`.
  With `-nats` the services use the caller's own NATS server.
  With `-envoy` the caller's own listener decides about the roles, and without it nobody holds a role.
  A caller that runs its own Dispatch and broker takes only `DIR/nats-service-token`, for `nats_daemon_service_token_file`.

- `start_event_bus NATSD STORE`

  starts NATSD (`packages/envoy/internal/testnats/cmd/natsd`) as the service `nats` on a port of its own choice, with its JetStream store in STORE, waits until it has provisioned `ENVOY_NOTIFICATIONS`, and sets `nats_url`

- `stop_pid PID` (in [`lib/process-tree.sh`](./process-tree.md#libprocess-treesh), which this rig sources)

  TERM, then KILL after 10 s, each sent through `freeze_if` held to the start time recorded for PID when the run learned it (`record_start`; `start_process` records each service, and a script records each `$!` and pid file it reads), so a pid whose process ended and passed to another process since, another user's or another run's, gets no signal; best effort, so a failed cleanup never hides the check that failed.
  An empty PID does nothing, a PID with no recorded start is named and left alone, and a PID that cannot name one process of the run (0 however spelled, so any value with a leading zero, 1, a negative or non-numeric value, the calling shell or its process group's leader) is refused with a printed line ([`signalable`](./process-tree.md#libprocess-treesh)), since `kill 0` signals the caller's whole process group

- `real_bin_path DEST NAME…`

  symlinks `DEST/NAME` to the real `NAME` binary `mise which NAME` resolves in the caller's own environment, for every `NAME`, and prints `DEST`:
  a devbox's own `jj` resolves through a shim chain that a pane's relocated `HOME` (`make_omp_home`) breaks, since mise has no pin for a directory whose global config a relocated `HOME` hides
  — `jj`'s own shim hands the call straight back to itself, exit 127.
  tmux also breaks for the daemon itself, which runs the first tmux on its own PATH past its launcher directory, under the pane environment:
  under a relocated `HOME`, a shimmed tmux run from a directory under the operator's real `HOME` finds that `HOME`'s mise config as a parent directory's config with no trust record, and exits 1, which the daemon's boot reads as a failed scrub of its private server's environment, not as no server, so boot refuses.
  Where mise pins no `NAME`, as on a host whose mise pins none of these tools, such as a Legion issue pod, `DEST/NAME` links to the first `NAME` on `PATH` that is the program itself ([`first_native`](./process-tree.md#libprocess-treesh)), past the wrapper scripts such a host puts first (a pod's `/opt/legion/bin/gh` and `jj`), since the daemon's boot refuses a `gh` past its launcher directory that is a script;
  it refuses, naming both reasons, where no `NAME` on `PATH` is the program itself either.
  mise pins no `NAME` where `mise which NAME` fails saying `NAME is not a mise bin` and `mise ls --current --missing` names no pin mise has not installed, since mise says the same words for a pin it has not installed.
  Every other failure of `mise which NAME`, as under a config mise does not trust or cannot read, and a pin not installed each stop the run, naming `NAME` and mise's own words, with no link made, so a host whose mise pins `NAME` never takes another `NAME`; mise's stderr never reaches a link, whose target is what mise prints on stdout.
  [`host_tools`](./host-tools.md#libhost-toolssh) links a directory of the same kind by another rule.
  A tmux daemon's own PATH must lead with its launcher directory, `<state_dir>/bin` (`legion_path`, `tmux.CheckLauncherFirst`), so this directory goes behind that one and ahead of the rest of the caller's PATH, which stays (`PATH="$(legion_path "$state_dir" "$(real_bin_path "$work/realbin" gh jj tmux):$PATH")"`):
  Stage 1 adds `real_bin_path "$work/realbin" tmux` to its daemon's PATH when its first tmux is a script or mise itself, and keeps a real tmux binary, such as CI's apt tmux, otherwise;
  the Claude Code backend proof adds `real_bin_path "$work/realbin" gh jj tmux` behind its launcher directory, and links the binary `pinned_bun` (below) names into that directory as `bun`

- `legion_path STATE_DIR [PATH]`

  prints the PATH a daemon whose `state_dir` is STATE_DIR starts under: its launcher directory, `STATE_DIR/bin`, and then PATH, the caller's own `$PATH` where it names none.
  A tmux daemon's boot and `legion config check` both refuse a PATH that does not lead with that directory (`tmux.CheckLauncherFirst`), since every pane's gh, git and jj are the wrappers the daemon writes there and an agent finds them on PATH, and a `runtime.tmux.pane_env` PATH is held to the same rule.
  It makes no directory: the daemon writes its own at its first boot.
  The operator walkthrough recorder (`docs/site/media/walkthroughs/legion-operator/record-casts.sh`) starts its daemon under it, with its own tools behind the launcher directory, and names `LEGION_E2E_RUN` and the panes' XDG directories in its `runtime.tmux.pane_env`.

- `pinned_bun REASON`

  prints, by its absolute path, the binary the first `bun` on `PATH` runs (its `process.execPath`), once that bun has said it is the release `$root/.bun-version` pins.
  A caller starts that binary by its path, since the first `bun` can be a version manager's shim, which runs a Bun only where it finds its own configuration.
  The Claude Code backend proof starts `bun` by name in two places: `check_github_apps` ([`lib/github-apps.sh`](./github-apps.md#libgithub-appssh), through `read_app_logins`) and the reading of its step records (`read_step_models`), under a `PATH` whose first `bun` is the binary this prints, which the proof links into `real_bin_path`'s directory.
  One `bun -e` prints the release (`Bun.version`, which `packages/claude-envoy/scripts/build.ts` holds to the pin too) and the path on stdout, and only stdout is read, so a warning on stderr is part of neither.
  It refuses a `$root` that holds no `.bun-version` file, and a `PATH` with no `bun` on it, the second naming the release the file pins.
  It also refuses a bun that cannot run with that run's own stderr, which it keeps in a scratch file under `$work`, another release naming REASON, what the caller runs on the pinned one, and a path that is no absolute executable.
  The Claude Code backend proof, [`single-node-acceptance.sh`](../single-node-acceptance.md#single-node-acceptancesh), `proof_prerequisites` of [`lib/tmux-proof.sh`](./tmux-proof.md#libtmux-proofsh) and pi-legion's skill-scenario rig each call it once, before the first Bun they start.
  A test that runs the skill-scenario rig's functions without its top sets `bun_bin` with `bunBinLine` (`packages/pi-legion/scripts/skill-scenarios/rig-test-fixtures.ts`).
