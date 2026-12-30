# results-many-heads-history.sh

Runs the history, timeout, and cold-read cases from [`results-many-heads.sh`](./results-many-heads.md).
The wrapper selects the `c9` history groups and `c7179-cold-long-history-miss`, including the oracle and control cells those cases use.

Tools: `go`, `bun`, `curl`, `psql`, `openssl`, `python3`, `git`, `tar`, `jq`, `nproc`, `sha256sum`, `base64`.
Cases: `c9a`, `c9b`, `c9c`, `c9d`, `c9e`, `c9f`, `c9g`, `c9h`, `c9i`, `c9j`, `c9k`, `c9l`, `c9m`, `c9n`, `c9o`, `c9q`, `c7179-cold-long-history-miss`.

Run with the [build Job's script step](./daemon-go-job.md#script-steps):

```sh
scripts/e2e/daemon-go-job.sh --ref <commit> --no-nats \
  --step 'script:scripts/e2e/results-many-heads-history.sh' \
  --env RESULTS_MANY_HEADS_BASELINE=87434baede0a3a710905dbc369e2248b3bfe5cb0 \
  --out <evidence-directory>
```

The wrapper takes the other [inputs](./results-many-heads.md#inputs) of `results-many-heads.sh` and keeps the same evidence.
It does not download a released client.
It starts each seed and cell stack only after the preceding one stops.
Every invocation builds the servers and supporting binaries it needs and packs the checkout's client into its own fresh work directory, and takes no server binary and no packed client from an earlier run, including where `RESULTS_MANY_HEADS_CACHE_DIR` is inherited.
The Go builds use the caller's build and module caches, or Go's defaults. The wrapper does not clear them.
The run prints the duration of the build phase, the client phase, each seed and each cell, and records those values in `timings.txt`.

## Cold long-history comparison miss

In the long-history repository (`acme/many-heads-history`), intake records the pull requests, including the selected merge and seven later merges.
A keyed server records one result at a later merge and stores its comparison with the selected merge.
A server without the GitHub App key records six results at the other later merges, leaving their fixed-commit comparisons absent.
The cell checks this before it starts a fresh keyed server to read the issue.

The head's packaged client reads `dispatch results --json` through the capturing proxy, once cold and once warm.
The cell then deletes the six comparisons from `commit_holds`, checks again that only the stored one is left, and reads `GET /api/v2/issues/{key}/checks` through the same proxy, once cold and once warm.
The server reads PostgreSQL through the calibrated delay proxy, and the fake GitHub applies the configured route delays.
Each of the four reads must succeed in under 60 seconds, match the fixture's bases for every check, and place all seven `w-after` results at their basis.
Each cold read must fetch each of the six missing comparisons exactly once and send no other GitHub request except to obtain an installation token.
Each warm read must send nothing, and the six comparisons must now be in `commit_holds`.
The test-hooks control, `DISPATCH_TEST_RESULTS_MISS_MODE=every_get`, must break the send-count assertion of both cold reads by also requesting a comparison that the writer stored.

`comparison-miss.json` in each cell's evidence directory contains the four reads' durations, expected and actual requests, comparison bases and verdicts, logged causes, the before and after values of `envoy_dispatch_github_requests_total{caller="results"}`, and the rows read from `commit_holds` before and after each read.
