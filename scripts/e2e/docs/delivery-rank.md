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
The compatibility steps start a local Envoy listener so Dispatch receives the actual state messages on JetStream.
No agent, Docker, live GitHub App or deployed Dispatch is required.

The proof also reads the three lines that the daemon writes for its delivery-rank state: the start line, the unread line and the taken-decision line.
After each step, it checks the lines of every project and every proxy that the step made.
Each daemon start has one start line, which names the rank state that the store held at that start.
Each write of the rank state has one line, which equals that write as the store records it.
To keep that record, the proof adds triggers to each daemon database before each start of this build's daemon.
One trigger keeps every write of the rank state.
The other keeps the mark that the daemon's intake writes for each read of Dispatch's delivery rank that the daemon applies, with the boot that applied it.
Each trigger also keeps the transaction of its row.
Before the first start of this build's daemon, the proof also keeps the boots that the store records and the rank state that it holds.
Each taken-decision line carries Dispatch's answer as the proxy saw it, with the waiting and returned issues of the request that the daemon sent.
Each read that the daemon applied has one line that answers it, a taken-decision line or a set-aside line, in the order the boot applied the reads.
That line names the ask of the read's mark, and the line's write, where it wrote the rank state, is in the transaction that applied the read.
A line that closes a decision names the ask of the read that took that decision.
Each read that the proxy held and the daemon set aside, and each read that the proxy refused, has one set-aside line.
The reason and the since of that line are the same, word for word, as the unread state that the store held after it.
The archived base daemon writes its log through its own binary, which the check cannot read.
So the check leaves out only the boots that the store recorded before the first start of this build's daemon, and a project that only the archived daemon ran.
It checks every start of this build after them, and the first start line names the rank state that the archived daemon left.
The step's output names each boot that the check leaves out.

Run it on Linux with Go, git, jj, tmux, jq, awk, tar, Python 3 and libpq.
The PostgreSQL role must be able to create and drop databases.
The harness starts its own `nats-server` with JetStream.
Set `LEGION_E2E_NATS_BIN` to use an installed server instead of building the pinned version.

`--base-commit` selects a commit before the reader release.
It defaults to the merge base with `origin/main`.
The proof fetches main without blobs if the checkout is shallow or lacks `origin/main`.
If the merge base already contains the reader, the proof uses the newest first-parent commit of main without it.
The archived base costs two serial Go builds, one for `legion` and one for Dispatch, plus the disk space for the extracted tree.
The proof pays that cost once per run that selects steps requiring a base.

Set `DELIVERY_RANK_STEPS` to a comma-separated list of check IDs or exact step names.
For example, `DELIVERY_RANK_STEPS=c-order,c-unread-move` selects the return-order cases, both holder comparisons, and the waiting issue moved during a read.
`DELIVERY_RANK_STEPS=c-unread-link,c-scope-expiry` selects the link added during a read and the timed reread for hidden inputs.
`DELIVERY_RANK_STEPS=c-order-holders-priority-first,c-order-holders-board-rank-alone,c-unread-holder` selects the three slot-holder steps.
The first two check that a holder inherits its dependent's rank without becoming a P0 holder.
The third checks that a holder's board move makes the daemon discard an answer that was still in flight.
`DELIVERY_RANK_STEPS=c-unread-waiting` selects the step in which a prerequisite finishes during a read, so one more issue waits for a slot.
It checks that the daemon discards the answer in flight and that the slots line then names that issue as the first waiter.
`DELIVERY_RANK_STEPS=c-decision-lines` selects the step that reads the rank lines of one project whose daemon reads Dispatch through a proxy.
It starts the daemon on a fresh database, takes decisions, holds a read while a waiting issue moves, refuses reads, closes a decision with a board move, and restarts the daemon.
It compares each line with Dispatch's answer, the daemon's request, the stored rank state and the moments that the proof observed.
The script stops at the first failure.
`DELIVERY_RANK_EVIDENCE_DIR` keeps the transcript, driver output, and NATS, daemon and Dispatch logs.
If unset, the script creates and prints a directory under `TMPDIR`.
