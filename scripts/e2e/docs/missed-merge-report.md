# missed-merge-report.sh

The proof boots the daemon and a scratch Dispatch on the caller's PostgreSQL server, with a NATS server of its own and a GitHub stand-in.
A claimant takes the merger task, and the stand-in merges the task's pull request.
The driver sends the merger's completion through the daemon's HTTP API, once with the GitHub close delivery absent and once with that delivery present.
It reads the daemon's state and checks that the task leaves `merging` with the pull request and merge commit that GitHub returned.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/missed-merge-report.sh
```

The proof needs Go, Git, Jujutsu, Python 3, libpq, and a loopback PostgreSQL server with pgvector on which the caller can create databases.
It uses the [whole-daemon proof harness](lib/live-daemon-proof.md) and makes no calls to deployed Dispatch or GitHub.
`MISSED_MERGE_REPORT_EVIDENCE_DIR` names the directory where the harness keeps the transcript, proof output, and daemon and NATS logs.
