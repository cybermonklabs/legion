# lib/port-range.sh

The check of a fixed port against the machine's ephemeral port range, for a server that can take neither a held socket ([`lib/held-port.py`](./held-port.md)) nor port 0 with a report ([`lib/report-port.sh`](./report-port.md)), such as PostgreSQL and SeaweedFS in `dispatch-github-verified.sh`.
Sourced, never run; it needs nothing of its caller's.

```sh
. "$root/scripts/e2e/lib/port-range.sh"
ports_below_ephemeral_range "the file store" "$s3_port" "$s3_grpc_port" || refuse "…"
```

A port inside the ephemeral range can be held at any moment by a client socket of the run's own `psql`, `curl` or connection pool, or by one in TIME_WAIT, and the server's bind then fails with "address already in use".
A gVisor pod's range is 16000–65535: in one pod, 10 of 300 `psql` connections drew a source port in 19000–19999.
Linux's default is 32768–60999.

`ports_below_ephemeral_range LABEL PORT...` reads the range from `/proc/sys/net/ipv4/ip_local_port_range` (`E2E_EPHEMERAL_RANGE_FILE` names another file, for the library's test) and:

- succeeds when no PORT lies inside it (a port above the range is as safe as one below);

- fails with 1 when any lies inside, naming LABEL, those ports, the range and the file on stderr;

- fails with 2 on a word that is no port;

- says on stderr that nothing was checked, and succeeds, when it cannot read the range or the file holds no two numbers, so a run on a machine without that file goes on and never reads as checked.
