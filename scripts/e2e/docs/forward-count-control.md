# forward-count-control.sh

The proof checks that the forward-count command exempts a real merger return when the required check failed at its head.
The daemon records the return through `POST /legion/v1/phase/backward`.
The Envoy listener accepts the signed check run, workflow run and check suite events, and the driver waits for Dispatch to apply them before reading its result.
The GitHub stand-in answers the delivery settings' workflow lookups but serves no check runs, so the collector's answer must come from Dispatch's stored CI events.

```sh
bazel test //scripts:forward_count_control_test
```

The target declares its binaries and uses its own PostgreSQL service.
For a direct run, install the repository's Bun dependencies and provide a loopback PostgreSQL server whose role can create and drop databases.

```sh
LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/forward-count-control.sh
```

`--control no-failure` changes only the check conclusion to passing.
The summary must then report `ACME-1 unexplained` instead of `ACME-1 exempt:ci`.
`FORWARD_COUNT_CONTROL_EVIDENCE_DIR` names the output directory for the daemon, Dispatch and listener logs and the collector's records.
