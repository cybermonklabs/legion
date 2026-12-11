# agents.sh

- `agents.sh`

  one key at two steps keeps one agent and session through a failed review (`implementer:a reviewer implementer:a`).
  An unkeyed later step runs a second agent of the role, `implementer-2`, in its own session (`implementer reviewer implementer`).
  One key across roles runs on one claim and session (`implementer:a tester:a reviewer`), while removing step 2's key gives it its own agent.
  The real daemon and Dispatch record each run, and `dispatch steps`, run as a person, prints the same agents.
  No GitHub, no cluster.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/agents.sh
```

This pre-merge proof drives four owner plans through the whole daemon and the real Dispatch server this checkout builds.
It needs Linux, `go`, `git`, `jj` 0.38 or later, `bun` after `bun install`, `awk` and `python3`.
The caller supplies loopback PostgreSQL with `pgvector` and a role that can create and drop Dispatch's private database.
The script starts no database and reaches no GitHub or deployed service.
It uses [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh) for the `prerequisites`, `broker`, `driver` and `proof` checks, a private JetStream NATS server, and an e2e driver of `TestAgentsLive` in `internal/daemon/agents_live_test.go`.
`require_dispatch_cli` checks `bun` and `node_modules` and sets `LEGION_E2E_REPO_ROOT`.

| check | driven and read back |
| :--- | :--- |
| `role-two-times` | The owner gives `implementer:a reviewer implementer:a`; a failed review returns to step 1 in the implementer's session, approval reaches step 3 in that same session, and its task names steps 1 and 2's latest reports; after retro and merge, all runs of steps 1 and 3 name one claim and session, and step 2 names the reviewer in another session. |
| `second-agent` | The owner gives `implementer reviewer implementer`; approval reaches step 3 as `implementer-2`, launched once as implementer with no resumed session, its task naming steps 1 and 2's reports; it also runs retro; the three step records name three claims and distinct sessions. |
| `one-key-two-roles` | The plan `implementer:a tester:a reviewer` relaunches the implementer's claim as tester, resuming its session file and id, then as implementer for retro; the first two records name one agent and session, and the third another. |
| `control-no-key-on-step-2` | The plan `implementer:a tester reviewer` launches a separate tester in its own session; the implementer's claim is launched once up to step 2. |

Each walk runs `dispatch steps --issue <KEY>` as the person who set up the project, with their real personal token, and compares the printed first-run agents to the records.
The driver uses the package's fake GitHub REST API, placeholder App tokens, `noticeListener` and fake runtime panes.
It proves neither real pod slots nor model conversations.
`AGENTS_EVIDENCE_DIR` defaults to a fresh directory under `TMPDIR`, kept and printed, and holds the transcript, NATS, daemon and Dispatch logs, and driver output.
`AGENTS_CHECKS` selects checks by exact name, as a comma-separated list such as `AGENTS_CHECKS=one-key-two-roles`; unset or empty, it selects all four.
The selected checks run in the table's order, each on the issue it walks in a full run, and a run that selects checks proves only those checks.
A name that is no check fails the run before any check runs, on a line that starts `FAIL check selection:`.
A successful script prints `agents e2e: PASS in <n>s` and exits 0.
