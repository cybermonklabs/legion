# delivery-rank.sh

- `delivery-rank.sh`

  Dispatch ranks the daemon's waiting line, including returns, prerequisites and inputs the caller cannot see.
  The proof changes project settings while daemons run, holds and refuses rank reads, and checks mixed releases and `legion rank-readers`.
  No Docker, model, GitHub App or deployed Dispatch.

  See [delivery-rank.sh](#delivery-ranksh).

```sh
LEGION_TEST_PG_DSN='<loopback PostgreSQL with pgvector>' bash scripts/e2e/delivery-rank.sh [--base-commit <rev>]
```

This proof drives Dispatch and the whole daemon through real API calls and JetStream events.
Each step uses fresh projects and isolated databases.
The daemon runs with a fake claim runtime, or with the OMP stand-in when the proof starts the archived `legion` executable.
The archived `legion` executable starts on an empty database of its own, which its boot migrates to its release's schema, since every daemon of one database moves to a release together.
A step that starts the current build on that database after the archived one stops upgrades it, as a deployment's roll does.
The compatibility steps start a local Envoy listener so Dispatch receives the actual state messages on JetStream.
No agent, Docker, live GitHub App or deployed Dispatch is required.

Run it on Linux with Go, git, jj, tmux, jq, awk, tar, Python 3 and libpq.
The PostgreSQL role must be able to create and drop databases.
The harness starts its own `nats-server` with JetStream.
Set `LEGION_E2E_NATS_BIN` to use an existing server instead of building the pinned version.

`--base-commit` selects a commit before the reader release.
It defaults to the merge base with `origin/main`.
The proof fetches main without blobs if the checkout is shallow or lacks `origin/main`.
If the merge base already contains the reader, the proof uses the newest first-parent commit of main without it.
The archived base costs two serial Go builds, one for `legion` and one for Dispatch, plus the disk space for the extracted tree.
The proof pays that cost once per run that selects steps requiring a base.

For a prepared run, pass `DELIVERY_RANK_DRIVER` (the prebuilt `-tags e2e` daemon test binary).
The shared helper then builds no driver.
`DELIVERY_RANK_TIMEOUT` sets its test deadline, 20 minutes by default.
These optional inputs also avoid builds inside the existing driver:

| Input | Used by |
| --- | --- |
| `LEGION_E2E_ADMISSION_DISPATCH_BIN` | Every step that starts the current Dispatch |
| `LEGION_E2E_ADMISSION_CURRENT_BIN` | Selected steps that run the current `legion` CLI |
| `DELIVERY_RANK_BASE_DISPATCH` | `c-compat-old-dispatch`, which requires a real server without the rank route |
| `DELIVERY_RANK_BASE_LEGION` | Selected steps that run an archived daemon |
| `LEGION_E2E_ADMISSION_OMP_STANDIN` | The worker fixture when a prebuilt archived daemon is supplied |

Only inputs used by the selected steps are read.
With no relevant prebuilt input, the existing source-build route remains available, including `--base-commit`.
With prebuilt base inputs, `--base-commit` requires their own `vcs.revision` to match and `vcs.modified` to be `false`.
Dirty builds and binaries missing either stamp are refused.
The archived server must still answer the rank route with 404; the current daemon must record `RankReasonNoRoute` and start no new run despite free capacity.

The continuation-aware order cases are `c-order-case-1`, `c-order-case-2`, `c-order-case-3`, `c-order-case-4-priority-first` and `c-order-case-4-board-rank-alone`.
They first require permitted send-backs to take their next implementing task on their original permit and counted row.
Their rank and band comparisons then use genuinely unpermitted first tasks, created after that project's cutover.
`c-chain-p0` requires P0 to wait at the ordinary ceiling.
`c-unread-return` holds a real completed rank answer while a permitted send-back takes its next task, then refuses the follow-up read to prove that the stale answer starts no new run.

Set `DELIVERY_RANK_STEPS` to a comma-separated list of check IDs or exact step names.
For example, `DELIVERY_RANK_STEPS=c-order,c-unread-move` selects the return-order cases, both holder comparisons, and the waiting issue moved during a read.
`DELIVERY_RANK_STEPS=c-unread-link,c-scope-expiry` selects the link added during a read and the timed reread for hidden inputs.
`DELIVERY_RANK_STEPS=c-order-holders-priority-first,c-order-holders-board-rank-alone,c-unread-holder` selects the three slot-holder steps.
The first two check that a holder inherits its dependent's rank without becoming a P0 holder.
The third checks that a holder's board move during a read makes the daemon read again before it counts the holders below the first waiter.
`DELIVERY_RANK_STEPS=c-unread-waiting` selects the step in which a prerequisite finishes during a read, so one more issue waits for a slot.
It checks that the daemon takes the answer in flight with no count of the holders below the first waiter, and counts them from the next read.
The script stops at the first failure.
`DELIVERY_RANK_EVIDENCE_DIR` keeps the transcript, driver output, and NATS, daemon and Dispatch logs.
If unset, the script creates and prints a directory under `TMPDIR`.
