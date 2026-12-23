# held-merge-close.sh

The daemon starts verification when a child already in `merging` receives its task's GitHub merge event.
The proof also checks that an early merge does not move a stopped or implementing child into verification.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/held-merge-close.sh
```

Run on Linux with Go, awk and Python 3, and an isolated loopback PostgreSQL server.
The [shared live-daemon harness](./lib/live-daemon-proof.md#liblive-daemon-proofsh) starts a native NATS server and runs `TestHeldMergeCloseLive` with the `e2e` build tag.
No agent, GitHub service or Kubernetes cluster is required.

The project has no separate production check.
Dispatch answers each verification read with one check against the child's merge commit.
Each subtest uses its own child.
The driver reads the daemon's state, the status writes Dispatch receives and the notes the daemon uploads.
It delivers the daemon's status-write echoes separately so it can check that none starts a new generation.

| Subtest | What it checks |
| :--- | :--- |
| `a-merging-child-enters-verifying` | A merge takes the child to `verifying` at `testing`, with its existing generation and a close wait. |
| `b-a-child-whose-check-passes-closes-on-its-checks` | A passing check closes the child, the daemon writes `done`, and the write's echo does not reopen it. |
| `c-a-check-with-no-pass-keeps-it-in-verifying-and-close-wait-md-names-it` | A missing result leaves the child in `verifying` without a `done` write, and the uploaded `close-wait.md` names the check. |
| `e-the-echoes-of-the-daemons-status-writes-leave-it-in-verifying` | The echo of the daemon's `testing` write leaves the child's phase and generation unchanged. |
| `g-a-refused-first-status-write-still-leaves-dispatch-at-testing` | The first write must get `409 ISSUE_CHANGED`; the daemon retries, Dispatch shows `testing`, and the echo leaves the child in `verifying`. |
| `d-a-merge-leaves-the-stopped-child-held` | The same merge event on a child whose task is stopped leaves it held at `todo`, with no daemon status write. |
| `f-an-early-merge-leaves-the-child-implementing` | The merge of a child's pull request during implementation leaves it implementing at the same generation, with no daemon status write. |

For a negative control of the retry, stop the status executor from retrying its first fenced refusal.
Subtest g must reach the refusal, then fail at `g-dispatch-shows-testing`.
A check that treats a missing result as a pass fails c, while b confirms that an actual pass still closes.

`HELD_MERGE_CLOSE_EVIDENCE_DIR` names the directory for the transcript, daemon log, NATS log and driver output.
The runner creates a fresh directory if the variable is unset.
