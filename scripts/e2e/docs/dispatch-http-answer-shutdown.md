# dispatch-http-answer-shutdown.sh

Run `TestSIGTERMWithBlockedWholeAnswerDrainsBeforeStopGrace` against a real Dispatch process and a client that stops reading a whole answer.
The case checks HTTP drain and concurrent document settlement during SIGTERM shutdown.

Tools: `bash`, `go`.
Cases: `TestSIGTERMWithBlockedWholeAnswerDrainsBeforeStopGrace`.

## Inputs and execution

Use native Linux with an isolated PostgreSQL test server.
The case requires an unsent TCP queue larger than 4,096 bytes, observed through `/proc/<pid>/net/tcp` before SIGTERM.
A gVisor run does not establish that send-queue precondition.
A sleeping handler or a run that never observes the queued bytes does not prove a blocked socket write.

The script requires `LEGION_TEST_PG_DSN` and passes it to Go as `DISPATCH_TEST_DATABASE_URL`.
Never use the shared sessions database from `OMP_SESSION_SQL_DSN_FILE`.
With `LEGION_TEST_PG_DSN` already set, run from the repository root:

```sh
bash scripts/e2e/dispatch-http-answer-shutdown.sh
```

The script runs only this named case in `packages/envoy/cmd/dispatch`.
Use the deployment's capable runner on native Linux for runtime qualification:

```sh
"$LEGION_REMOTE_TEST" --ref <full-commit> --class build-nosandbox-spot \
  --bazel //packages/envoy/cmd/dispatch:dispatch_alone_test \
  --test-arg '-test.run=^TestSIGTERMWithBlockedWholeAnswerDrainsBeforeStopGrace$' \
  --out /path/to/new-evidence.log
```

The Bazel target supplies its PostgreSQL server and prebuilt Dispatch fixture.
The daemon Go build Job (`scripts/e2e/daemon-go-job.sh`) runs under gVisor and does not qualify this socket-queue proof.
Do not pass a database credential through runner arguments.

## Required observations

The case serves a 32 MiB dashboard page through the real HTTP listener with reduced socket buffers.
It reads the 200 header, stops reading the body and observes the server's unsent TCP queue before sending SIGTERM.
The test shortens the whole-answer bound to one second.
The process must exit 0 within that bound plus one second from the header, before `stopGrace`.

Document edits owe settlement when SIGTERM arrives.
The case checks the stored settlement and the line `dispatch: settle documents with requests still in flight`.
Settlement must begin while the blocked answer still holds HTTP drain, not after waiting for its entire write bound.
The test log records the unsent queue size, header-to-exit time, SIGTERM-to-exit time and exit status.

## Negative control

Use a separate source snapshot with only the canonical writer's whole-answer deadline disabled.
Keep the case's one-second expected bound, blocked-socket precondition and settlement assertions unchanged.
Use the capable runner's generation- and digest-pinned source inputs for an unpublished snapshot, and build the process fixture from that patched source.
Run the same named case with the same service inputs into a separate evidence directory.
The control must fail and require the test's kill at `stopGrace`.
A control that never reaches the send-queue precondition proves nothing about the deadline.
Qualify the normal writer from an unmodified snapshot separately.
