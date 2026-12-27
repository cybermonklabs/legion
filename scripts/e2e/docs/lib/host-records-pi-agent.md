# lib/host-records-pi-agent.ts

The Oh My Pi control process launched by `PiHost` in the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
It reads `HOST_RECORDS_LAUNCH_JSON`, checks the supplied executable's version when a pin is present, and runs the real `omp --mode rpc` with the packed pi-envoy extension.
Its only project import is a type, so the same source runs alone from a pod ConfigMap.

The launch supplies private session directories, service and model URLs, storage mode, optional SQL DSN file and credential environment.
The wrapper sets exclusive session ownership and does not use Claude configuration or `LEGION_CLAUDE_SESSION_ID`.
A private loopback TCP gate lets `/nats` cut only this host's NATS connection.

RPC responses, including chunked protocol frames, are matched by request ID with an 80-second answer bound.
The wrapper waits for readiness and negotiates protocol version 2 before reporting its control endpoint.
Requests require `x-host-records-run` to match the run token.
`/state`, `/prompt` and `/rpc` use real omp RPC.
`/files` exposes only events, stdout and stderr; `/control` and `/clear-control` manage the opt-in proof file.
The endpoint reports which operation names occur in the packed bundle, and schedules refuse a requested control absent from that list.

Raw stdout and stderr remain private evidence below the session root.
The parent host owns wrapper termination and durable journal reads.
