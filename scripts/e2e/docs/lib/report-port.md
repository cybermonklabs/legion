# lib/report-port.sh

The read of the port a process that bound port 0 itself reported in its log (`nats-server -p -1`, a Bun fake, `kubectl port-forward :<port>`), which [`lib/rig.sh`](./rig.md#librigsh) and `envoy-session-delivery.sh` share.
Sourced, never run; it needs nothing of its caller's.

```sh
. "$root/scripts/e2e/lib/report-port.sh"
nats_port=$(report_port "$evidence/logs/nats.log" 'Listening for client connections on [^ ]*:')
reported_port "$work/logs/natsd.log" 'Starting http monitor on [^ ]*:' monitor_port
```

`report_port LOG PATTERN` prints the digits right after the first match of the extended regex PATTERN in LOG.
`grep -m1 -o` stops at the first line that matches but prints every match on that line, so only the first of them is read:
on `addr=127.0.0.1:41234 peer=127.0.0.1:59999` with the pattern `127\.0\.0\.1:`, the port is 41234, not 59999.
It fails while no line matches, so it is also the poll that waits for one.

`reported_port LOG PATTERN VAR` assigns VAR the port `report_port` prints, and fails, leaving VAR as it was, while `report_port` fails.
Its local's name is one no caller passes: `printf -v` would otherwise assign the local.
