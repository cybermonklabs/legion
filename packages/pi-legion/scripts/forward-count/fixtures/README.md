# The real entries this count's tests read

Each file here contains one entry from a real session in the transcript store.
In `real-ask-envoy.jsonl`, we replaced the issue key with the neutral key `ACME-1109` and kept the rest of the entry unchanged.
The first line is the session header, with `copiedFrom`: the host, the session, the file, the line and the store's load time.
We checked each entry for credentials before copying it.

| File | The entry | Session | Line | The store loaded it |
| --- | --- | --- | --- | --- |
| `real-ask-envoy.jsonl` | the daemon's ask to merge the base forward, as the Envoy renderer delivered it to the implementer | `01a21150-9f6d-7151-8882-ce4b4b4b44fe` (host `legion-infra`) | 5172 | 2026-11-26 04:01:56.501Z |

Copy entries only for pull requests in this repository.
Do not include terms that the repository's leak check forbids.

**The worker stream holds no such ask.**
The daemon publishes the ask only to the role's own Envoy topic (`packages/daemon/internal/record/outbox_pull_requests.go`'s `MergeForwardAsk`, published by `packages/daemon/internal/daemon/merge_forward.go`).
The reading on 2026-11-26 at 02:30Z covered every host the store holds since 2026-11-01.
The ask's sentence `a second read of GitHub confirmed it` appears in 2,372 `custom:envoy-message` rows, 427 tool results, 6 assistant messages and 1 `user:agent` row (an IRC relay inside a development session).
It appears in no `kind = 'user'`, `role = 'user'` row, which is the row type for a worker-stream task.
The control query found 2,992 worker-stream task rows containing `Phase: retro` in the same window, so the query can read task rows.
