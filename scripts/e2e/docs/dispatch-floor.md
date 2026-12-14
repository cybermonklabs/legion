# dispatch-floor.sh

- `dispatch-floor.sh`

  Starts an ordinary todo root on the fixed Dispatch in `.github/dispatch-floor.yaml`.
  Its old-daemon control must fail the same root-start assertion, not build or setup.
  No agents or deployed services.
  See [dispatch-floor.sh](#dispatch-floorsh).

```sh
LEGION_TEST_PG_DSN='<loopback PostgreSQL with pgvector>' bash scripts/e2e/dispatch-floor.sh
LEGION_TEST_PG_DSN='<loopback PostgreSQL with pgvector>' bash scripts/e2e/dispatch-floor.sh --negative-control
```

Both commands run only `TestDispatchFloorLive` through `lib/live-daemon-proof.sh`.
The positive command builds this checkout's daemon test driver and the exact Dispatch tag and commit in `.github/dispatch-floor.yaml`.
Its helpers are copies of the delivery-rank proof's `prepareBaseDispatch`, `oldBoard`, `project`, `todo` and `newWinner`, with their callees, under floor names in `packages/daemon/internal/daemon/dispatch_floor_driver_live_test.go`; the delivery-rank suite can change without reaching this proof.
Success requires a fresh ordinary root's admission slot, `in_progress` in Dispatch, and an architect launch in the fixture runtime.
It asserts no incidental rank-reason text.

The negative command archives daemon `47a8e01774cf45e16632cd7156c2213f4b5af4bb`, copies only the proof's two files, `dispatch_floor_live_test.go` and `dispatch_floor_driver_live_test.go`, over it, and runs the same named proof.
It passes only when `TestDispatchFloorLive/root-start` fails while waiting for the root's admission slot, with the proof's root-start failure marker.
Build, database, server and fixture-creation failures are not successful controls.
The Dispatch floor stays the same in both commands.
Neither command builds an unused historical daemon executable.
Both commands print the SHA-256 of those two files as they compile them.

Run on Linux with Go, git, jj, Bun, yq, awk, tar, Python 3 and libpq.
The PostgreSQL role must be able to create and drop databases; each invocation owns separate Dispatch and daemon databases and a JetStream server.
No session-store database or `OMP_SESSION_SQL_DSN_FILE` is used.
The script fetches blob-filtered release history when its checkout is shallow, and uses `packages/envoy/scripts/build-dispatch-build.sh` for the historical build.
Set `DELIVERY_RANK_BASE_DISPATCH_BUILD` to an absolute directory restored from the historical-build cache; its `COMMIT` must equal the fixed floor and its `envoy-dispatch` must be executable.
Without that setting the script builds into its own temporary directory.
On a cache hit the fixture archives only `packages/envoy`, which preserves the server's working directory and checkout config.
The pinned server embeds its migrations and uses the fixture's own home for user files; its dashboard build is absent from either source archive.
`DISPATCH_FLOOR_EVIDENCE_DIR` keeps transcripts and the driver, NATS, daemon and Dispatch logs; when unset, a fresh evidence directory under `TMPDIR` is kept and printed.
`LEGION_E2E_NATS_BIN` can name an installed NATS server.

Native CI runs the positive proof and control when Bazel reaches the floor targets.
The legion release runs the positive proof at the release commit and publishes `dispatch-floor.json` only after it succeeds.
The metadata's flat string keys are `tag`, `commit` and `job`, the last being the exact successful proof job URL from GitHub's current `job.check_run_id`, server, repository and run contexts.
