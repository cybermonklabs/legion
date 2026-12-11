# Metrics serving proof

`bash scripts/e2e/metrics-serving.sh` starts the daemon and Dispatch against two temporary databases and a NATS server of its own.
It publishes an issue, waits for the daemon to record that event, then checks the unauthenticated metrics response and the loopback-only profiler.
The GitHub App service is a local stand-in; the daemon, its API, PostgreSQL and NATS are real.

The proof needs `LEGION_TEST_PG_DSN` naming a loopback PostgreSQL instance whose user can create and drop databases.
It also needs `LEGION_SMOKE_BIN` and `LEGION_SMOKE_DISPATCH_BIN`, executable paths to the daemon and Dispatch binaries;
`LEGION_E2E_NATS_BIN`, the NATS server binary; and `LEGION_OMP_PATH`, the Oh My Pi binary.
The daemon binary must be built from the checkout, as checked by `scripts/e2e/lib/built-from.sh`.

Set `LEGION_SMOKE_HOME` to a dedicated Oh My Pi home and `LEGION_SMOKE_PROFILE` to a profile in that home.
The profile needs compatible Legion and Envoy plugins and a model entry.
The proof does not make a model request.
Set `TMPDIR` to a short, private directory for its logs and generated credentials.
The daemon creates a Unix socket below it, and the socket path must fit the host's length limit.

Build the two binaries from the checkout, then run:

```sh
(cd packages/daemon && go build -o "$LEGION_SMOKE_BIN" ./cmd/legion)
(cd packages/envoy && go build -o "$LEGION_SMOKE_DISPATCH_BIN" ./cmd/dispatch)
bash scripts/e2e/metrics-serving.sh
```

The proof prints the family and sample counts and the non-loopback connection result.
It stops its own processes, drops its own databases and removes generated credentials.
It retains its evidence directory, whose path it prints, for inspection.

For the route negative control, remove the `GET /metrics` route, rebuild the daemon and run the proof again: the scrape must fail with 404.
Restore the route and rebuild before a normal run.
Binding the profiler to all interfaces must make the non-loopback probe fail.
