# role-publishers-retry.sh

- `role-publishers-retry.sh`

  Runs the daemon's ten role-message flows over nine outbox kinds, the stall teller and the phase reminder against this checkout's listener and a three-server JetStream cluster.
  The conflict notice is a separate `role_message` flow; `conflict_confirm` publishes no message.
  Rows a to e cover a stalled NATS publish and recovery under one key, a sealed stream's `409 stream_refused`, each reachable final 4xx, sender-rate refusals, and each no-live-holder state.
  Row b runs last: its first case seals the listener's stream for good, and each of its cases claims a role its holder already holds since row e's `/release`.
  `ROLE_PUBLISH_EVIDENCE/load.log` holds, from the cluster's boot to the rig's exit, a load sample every 2 s and each row's and driver's start and end: one `nats` line per server (`/jsz`'s `api.total`, `api.errors`, `consumers`, `messages` and its answer time), one `procs` line (the CPU and RSS of each rig process) and one `node` line (the load average, CPU busy, and the cgroup's CPU use, throttling and memory).
  It decides no verdict.
  Request faults and NATS state changes make the real listener write the answers; the HTTP gateway records and forwards them without replacing them.
  The daemon has no source session and is not sender-rate limited.
  The teller and reminder name their source session and receive `202 kept`, not 404, for an unheld role; the role's next holder receives each kept notice once through its durable consumer.
  Beside these live rows, four contract tests of the teller's and reminder's answer rules run by name, for the no-holder 404 the live listener does not give them.

  Run `bash scripts/e2e/role-publishers-retry.sh` in a builds Job with a PostgreSQL 18 pgvector sidecar, never in an issue pod.
  Set `LEGION_TEST_PG_DSN` to that loopback test server, with permission to create and drop databases, and `TMPDIR` to the Job's scratch volume.
  Needs `go`, `bun`, `curl`, `jq`, `flock`, `python3` with libpq, GNU coreutils, and download access for the Go and Bun dependencies.
  The script builds the listener and e2e Go driver from the checkout and installs the checkout's pinned `nats-server`; `ROLE_PUBLISH_NATS_BIN` may name an already built copy.
  The NATS client and monitoring ports, the fault proxy, the control service and both listener HTTP sockets are kernel-chosen ports bound on loopback.
  The three NATS route ports are picked unanswered below the kernel's ephemeral range, since every cluster member must name every route at its start.
  The open listener starts once every NATS member shows each stream the listener's start made, with its leader and its three members (`listener-streams.txt` in the evidence).
  The control service registers again on a 503 naming `consumer_error`, `no_grant` or `consumer_limit` or with `Retry-After`, after envoy-client's 250 ms pause, for one live window or to its deadline.
  No Docker, model credential, shared NATS server or live sessions database is used.
  `ROLE_PUBLISH_WORK` may name the run's build scratch (binaries, NATS stores, configs), `ROLE_PUBLISH_EVIDENCE` its logs and verdicts alone (default `ROLE_PUBLISH_WORK/evidence`), so a Job uploads the evidence without the build scratch, and `ROLE_PUBLISH_GO_LOCK` its Go lock.
  Every Go build takes that lock with `GOGC=20`, `GOMAXPROCS=2`, `-p 1`, `-gcflags='all=-N -l -dwarf=false'` and `-ldflags='-w -s'`, and each daemon driver holds it for its whole `go test` run.
  The script keeps its evidence under `ROLE_PUBLISH_EVIDENCE`, preserves every test command's exit status, requires each named test's verdict and prints one verdict per case and publisher.
  `--nats-only` boots the three-server cluster, proves its meta group formed, and stops it, with no Go build, Bun or PostgreSQL when `ROLE_PUBLISH_NATS_BIN` names a `nats-server`.
  It exits 0 only when every live row and the four contract tests pass.
