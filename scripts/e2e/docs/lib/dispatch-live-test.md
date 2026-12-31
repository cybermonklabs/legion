# lib/dispatch-live-test.sh

`dispatch_live_test LABEL TEST` runs [`dispatch-capability-checks.sh`](../dispatch-capability-checks.md#dispatch-capability-checkssh).
The script sets `root`, sources this file, and calls `dispatch_live_test 'dispatch capability checks' TestCapabilityChecksLive` as its last statement.

The function reads `LEGION_TEST_PG_DSN` and `DISPATCH_BIN`, then drops every other `DISPATCH_*`, `ENVOY_*` and `NATS_*` variable and the libpq host inputs `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`.
A `DISPATCH_BIN` that names no executable file fails the prerequisites step, naming its path.
The DSN must name a loopback server ([`lib/loopback-dsn.sh`](./loopback-dsn.md#libloopback-dsnsh)).
It builds the checkout's `envoy-dispatch` unless `DISPATCH_BIN` supplies it.
It then runs `go test $(packages/envoy/scripts/nats-server-stamp.sh) -tags e2e,testhooks -run '^TEST$' ./cmd/dispatch` with the binary and the DSN in `DISPATCH_TEST_HEAD_BIN` and `DISPATCH_TEST_DATABASE_URL`, and requires TEST's own `--- PASS` line ([`lib/go-tests-passed.sh`](./go-tests-passed.md#libgo-tests-passedsh)).

Its work directory under `TMPDIR` is named for LABEL, a dash for each space.
The EXIT trap removes it after a pass, and after a failure keeps the test log and names the directory.
The last line is the verdict, `LABEL e2e: PASS in <n>s: TEST passed`, or `LABEL e2e: FAIL at <step> ...`, through [`lib/run-verdict.sh`](./run-verdict.md#librun-verdictsh): the function ends in `run_end`, and each script's call of it is the script's last statement.
