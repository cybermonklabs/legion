# lib/held-port.py

Starts a server on a TCP port the kernel chose, and holds that port from the choice until the server serves on it, so nothing else can take it in between.
Python 3.9 or later, standard library only.
It replaces picking a port that was free a moment earlier and passing its number:
such a port can be taken before the server binds it, and the bind then fails with `address already in use`.
The server must adopt an inherited listening socket:
`ENVOY_LISTEN_FD` (envoy-listener), `DISPATCH_LISTEN_FD` (envoy-dispatch) or `LEGION_LISTEN_FD` (`legion start`).

```sh
# One server: the helper listens on 127.0.0.1:0 and becomes the server.
python3 scripts/e2e/lib/held-port.py exec --port-file "$work/dispatch.port" \
  --fd-env DISPATCH_LISTEN_FD \
  --env DISPATCH_PORT={port} --env DISPATCH_SERVER_URL=http://127.0.0.1:{port} \
  -- packages/envoy/scripts/serve-dispatch.sh "$work/envoy-dispatch" &
server_pid=$!                       # the starter's PID, which ends the migrate step at a stop, and then the server's own

# A port that outlives restarts: a keeper holds it, and each start receives a copy.
python3 scripts/e2e/lib/held-port.py keep --port-file "$work/listener.port" --socket "$work/listener.sock" &
keeper_pid=$!                       # wait for listener.port before the first start
python3 scripts/e2e/lib/held-port.py exec --from "$work/listener.sock" \
  --fd-env ENVOY_LISTEN_FD --env PORT={port} -- "$work/envoy-listener" &
```

`exec [--host H | --from SOCKPATH] [--port-file F] --fd-env NAME [--env K=V]... [--pass NAME]... -- CMD [ARG]...` opens a listening socket on `H:0` (default `127.0.0.1`;
an IPv6 address such as `::1` works) or, with `--from`, receives one from the keeper at `SOCKPATH`.
It puts the socket on descriptor 3, inheritable, and keeps no other copy.
It replaces `{port}` in each `--env` value and in CMD and its arguments, sets each `K=V` and `NAME=3`, writes the port and a newline to F (a temporary file in F's directory, then a rename, so a reader never sees half a number) and executes CMD in its own process: `$!` is the server's PID.
With `--from` it also passes CMD the keeper's mark of this server, on an inheritable descriptor above 3; children that inherit it count as the server (see `keep`).
A socket or a mark the helper has no descriptor to spare for, or that comes with more than one descriptor, is a failure before CMD runs.
With `--pass NAME`, repeated for each name, CMD's environment is exactly each `NAME` of the helper's own environment, each `--env` pair and `NAME=3`, and nothing else, not even what Python adds to its own; a `NAME` the helper's environment lacks is refused before CMD runs.
A caller that must keep a setting out of every process's arguments exports it to the helper and names it with `--pass` (`lib/rig.sh`'s `start_held --setting`).
A failure before CMD runs exits 1 and names what failed on stderr; a CMD that cannot be executed exits 127 (not found) or 126, after F was written.
Either way the socket closes with the process and the port is free again.

`keep [--host H] --port-file F --socket SOCKPATH [--remove-socket-dir] [--events E]` holds one listening socket for its whole life and serves the unix socket `SOCKPATH`, answering each connection with a copy of the held socket (SCM_RIGHTS).
It writes F only once `SOCKPATH` listens, so a reader of F can start an `exec --from` at once.
Every server started from it serves the same port, and a restart cannot lose the port to another process.
It runs until killed: SIGTERM or SIGINT exits 0 and removes `SOCKPATH`; the caller's cleanup kills it.
A unix socket's path holds at most 107 bytes, so a caller keeps `SOCKPATH` in a short directory of its own; with `--remove-socket-dir` the keeper removes that directory too on every exit, so the caller's cleanup, which stops it, cleans the directory up.

Until the first server starts, a connection to a kept port waits in the socket's queue, and that server answers it.
Once every server the keeper handed the socket to is gone, the keeper accepts each connection and resets it at once, until the next server asks for the socket: a check that the server is down sees a reset, not a hang.
A server counts as gone only when the process that asked for the socket has exited and no process holds the mark `exec --from` passed it.
So a server that forks its worker and exits keeps the port, and so does one the keeper cannot see by process ID (another PID namespace).
A server that closes the mark and leaves the socket to a process that outlives the one that asked is taken for gone while it serves.

With `--events E`, the keeper appends a line to E for each thing it does, in order: `handed N` when it hands a server the socket, `closed pidfd N` once the process that asked for it has exited, `closed mark N` once no process holds a server's mark, and `reset` when it resets a connection.
N is how many servers hold the port after it.
In one step the keeper resets before it closes what it saw go, so a reader that sees a close has seen every reset before it.
`lib/test_held_port.py` reads these lines to show what the keeper did not do, without waiting for it.

Every stage proof and rig takes its servers' ports this way.
[`lib/rig.sh`](./rig.md#librigsh)'s `start_held`, `keep_port` and `start_kept` wrap it for the scripts that source the rig (Stage 1, `claude-backend-tmux.sh`, the docs rigs and the skill-scenarios rig).
A daemon always serves on a keeper's socket, since its `legion.yaml` must name the port before it starts.
A process that binds port 0 itself and reports what it got
— `nats-server -p -1`, a Bun fake, `kubectl port-forward :<port>` — needs no helper; the rig reads its report with [`lib/report-port.sh`](./report-port.md#libreport-portsh)'s `report_port`.
A port a person sets explicitly is used as given, and an occupied one fails with `address already in use`.
