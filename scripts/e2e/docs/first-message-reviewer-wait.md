# first-message-reviewer-wait.sh

Run the whole daemon with this checkout's listener, scratch Dispatch, PostgreSQL, NATS and Oh My Pi workers.
The proof sends a first message to the reviewer of an issue with no recorded pull request and checks that the daemon creates the reviewer's claim, starts no process, and names the wait for a pull request in the claim's last start failure.
In subtest `event` it reads the logged tries of the waiting launch, each 30 seconds apart at most.
In subtest `in-keep` it records the pull request within the message's Envoy keep and checks that the reviewer starts and reads that message first, once.
In subtest `leaves-workflow` a second issue's reviewer waits the same way, and the issue moves to backlog before a pull request is recorded.
That issue is its tree's root and this rig lingers for no time, so the tree's cleanup retires the waiting claim at once.
The proof looks up the claim by its token because the operator's inventory omits retired claims of closed trees.
It checks that the claim is retired, and that 35 seconds later, past the waiting launch's next try, it is still retired and no process has started.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/first-message-reviewer-wait.sh
```

The proof uses a scripted model, a GitHub stand-in that answers the pull request it records, and local worker processes, not Kubernetes issue pods.
A message whose Envoy keep ends before the pull request is recorded is the listener's to return to its sender as a dead letter;
the listener suite proves that with a controlled clock (`TestAKeptRoleCopyIsForwardedOrReturned` in `packages/envoy/cmd/listener`), since this rig cannot set the listener's clock.
Set `FIRST_MESSAGE_REVIEWER_WAIT_EVIDENCE_DIR` to keep the transcript.
Other inputs and teardown follow [lib/live-rig.sh](lib/live-rig.md).
