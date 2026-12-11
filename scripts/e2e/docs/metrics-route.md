# metrics-route.sh

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>' bash scripts/e2e/metrics-route.sh
```

The proof builds `legion` and Dispatch from the checkout and starts both against separate databases on the loopback PostgreSQL server named by `LEGION_TEST_PG_DSN` and a run-local NATS JetStream server.
It needs Go, Python 3, libpq, `psql`, `curl`, `jq`, OpenSSL, tmux, git, `jj` and `gh`.
It installs the pinned `nats-server` with Go unless `LEGION_E2E_NATS_BIN` names an executable.
The PostgreSQL login must be able to create and drop databases; Dispatch's migrations require pgvector and pg_textsearch.

The daemon's GitHub App boot reads go through a local HTTPS CONNECT fixture that serves only the App identity and an empty installation list.
The fixture never forwards a request to GitHub.
The daemon's plugin probe uses a stand-in because the proof starts no agent.

The proof creates twenty Dispatch issues and waits for their fact events to appear in the daemon's processed-event table.
A second database connection holds `legion.apply_fact` while a fact waits on it.
The proof reads the advisory lock and blocked connection from PostgreSQL, then requires the wait counter to grow while the lock is held and retain that growth after release.
It checks the exact change in the fact counter against the published fact events and refuses unexpected processed-event marks.
The unauthenticated scrape must contain every eager family and no family outside the catalogue; it prints event families not yet observed and requires fewer than 5,000 sample lines.
The profiler must answer on loopback and refuse the host's first non-loopback IPv4 address.
A host without such an address fails the proof.

The run writes logs and scrapes under `METRICS_ROUTE_EVIDENCE_DIR` when set, or a new evidence directory under `TMPDIR` otherwise.
It prints that directory on success or failure.
The proof removes its databases after stopping the processes it started.
The separate scratch directory is retained, but its generated configuration, keys and token files are removed.

To check the route control, remove the `GET /metrics` route from the daemon, rebuild through this script and run it again.
The first unauthenticated scrape must fail with HTTP 404 and the script must exit nonzero.
