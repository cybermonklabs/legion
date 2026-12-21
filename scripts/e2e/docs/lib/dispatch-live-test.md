# lib/dispatch-live-test.sh

`dispatch_live_test LABEL TEST` is the whole run of [`dispatch-openapi-document.sh`](../dispatch-openapi-document.md#dispatch-openapi-documentsh) and [`dispatch-capability-checks.sh`](../dispatch-capability-checks.md#dispatch-capability-checkssh), which differ only in the proof's name and its Go test.
Each script sets `root`, sources this file, and calls the function as its last statement, for example `dispatch_live_test 'dispatch capability checks' TestCapabilityChecksLive`.

The function reads `LEGION_TEST_PG_DSN`, `DISPATCH_BIN`, `ISSUER_BIN`, `BASE_BIN` and `BASE_COMMIT`, then drops every other `DISPATCH_*`, `ENVOY_*`, `NATS_*` and `SERVED_ADDRESSES_E2E_*` variable and the libpq host inputs `PGHOSTADDR`, `PGSERVICE` and `PGSERVICEFILE`.
An override that names no executable file fails the prerequisites step, naming the override and its path.
The DSN must name a loopback server ([`lib/loopback-dsn.sh`](./loopback-dsn.md#libloopback-dsnsh)).
Without `BASE_BIN`, it reads the merge base of `main` and the checkout's commit, or takes `BASE_COMMIT` ([`lib/merge-base.sh`](./merge-base.md#libmerge-basesh)), and builds that commit's `envoy-dispatch` in a directory of its own.
It builds the checkout's `envoy-dispatch` and `dev-oidc-issuer` unless `DISPATCH_BIN` or `ISSUER_BIN` supplies them.
It then runs `go test -tags e2e -run '^TEST$' ./cmd/dispatch` with the three binaries and the DSN in the `SERVED_ADDRESSES_E2E_*` and `DISPATCH_TEST_DATABASE_URL` variables, and requires TEST's own `--- PASS` line ([`lib/go-tests-passed.sh`](./go-tests-passed.md#libgo-tests-passedsh)).

Its work directory under `TMPDIR` is named for LABEL, a dash for each space.
The EXIT trap removes it after a pass, and after a failure keeps the test log and the merge base's history and names the directory.
The last line is the verdict, `LABEL e2e: PASS in <n>s: TEST passed`, or `LABEL e2e: FAIL at <step> ...`, through [`lib/run-verdict.sh`](./run-verdict.md#librun-verdictsh): the function ends in `run_end`, and each script's call of it is the script's last statement.
