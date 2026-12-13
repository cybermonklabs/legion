# assigned-merger-wake.sh

- `assigned-merger-wake.sh`

  Proves that a merger assigned to its issue's current merging entry still receives each message it is owed after its pod is released, while a new version of the tree's approved spec waits for a person.
  It also proves that the same closed design gate still holds work that has not started.
  The script runs `TestAssignedMergerWakeLive` (`packages/daemon/internal/daemon/assigned_merger_wake_live_test.go`) on the idle rig: a real daemon over a real PostgreSQL and nats-server, the real Envoy listener, real jj, and one real `legion launcher` per role with scripted agents.
  The test seeds two issues of one tree in `merging`, each with a merger assigned to its current merging entry.
  The idle tick releases both mergers' pods, and a new version of the tree's spec closes its design gate.
  A merge-queue removal then goes to the first merger and a CI settlement to the second, each through the daemon's intake.
  Each merger's resumed session must receive its message once while the gate stays closed and neither issue leaves `merging`.
  In the same window, the first phase of an unstarted member and a merger's start into `merging` must each record their design-gate wait and launch nothing.

With no argument the script tests the checkout it is in.
It prints the checkout's commit and every line the test logs from its own file: the commit, each assignment, release, gate, event, recorded wait and assertion, and any failure.
Then it makes one check per assertion:

- `removal-delivered`: the first merger's resumed session received the removal once.

- `settlement-delivered`: the second merger's resumed session received the settlement once.

- `first-phase-held`: the unstarted member's first phase recorded its design-gate wait and launched nothing.

- `merger-start-held`: the merger's start into `merging` recorded its design-gate wait and launched nothing.

- `gate-stayed-closed`: after each delivery and after the two held starts, the gate still waited on the new version and both issues stood in `merging`.

The run passes only when `go test` exited 0, its output holds the test's own `--- PASS: TestAssignedMergerWakeLive` line, and the test logged every assertion.
A skip, a missing line or a build failure is no pass.

`--controls` runs only the two live negative controls.
For each one, the script takes the tree of the checkout's `HEAD` into its work directory with `git archive`, applies one patch of `scripts/e2e/assigned-merger-wake/` there, and runs the same test in that tree.
A control therefore tests the committed tree and never an uncommitted edit.

- `held-message-gate.patch` restores the design-gate check that `deliverHeld` made before it woke any released merger.
  The test must fail waiting for the removal to reach its merger.

- `start-row-gate.patch` restores the design-gate check that `designGateHoldsStart` made for every merger start.
  The removal must still arrive, and the test must then fail waiting for the settlement to reach its merger.

A control counts only when the test logged both events and then failed on that line.
A patch that does not apply, a tree that does not build, a skip, a failure before the events or on another line, and the test binary's own timeout are each a setup failure, and the run fails.
`--controls` refuses to start while either patch is missing.
The third patch there, `first-phase-gate.patch`, drops the design-gate fence of a member's first phase in `designGateHoldsStart`.
It is the control of the `unstarted-first-phase` case of `TestUnstartedWorkStillWaitsForTheDesignGate`, not of this script.

Run from a full checkout with `go`, `git`, `jj`, `python3` and `grep` on `PATH`, and `tar` for `--controls`.
Set `LEGION_TEST_PG_DSN` to a dedicated loopback PostgreSQL where the test can create and drop databases.
Never use a sessions database.
The script refuses a DSN whose host is not loopback with exit 2, before it builds anything.

```bash
LEGION_TEST_PG_DSN='postgres://test@127.0.0.1:5432/legion_test?sslmode=disable' \
  bash scripts/e2e/assigned-merger-wake.sh [--controls]
```

When both `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL` are set, the test uses that JetStream server and empties its streams.
Both URLs must use `127.0.0.1` or `[::1]` with an explicit port, and the script refuses one set without the other.
With neither set, the script starts a nats-server of its own with JetStream: the binary `LEGION_E2E_NATS_BIN` names, or nats-server v2.15.3 installed with `go install` into the run's own `GOBIN`.
The test's `internal/testnats` refuses a server older than 2.15.3, so the script refuses such a `LEGION_E2E_NATS_BIN` before it builds anything.
The server listens on `127.0.0.1` at a client port and an HTTP monitoring port that the kernel picks.
The script exports both URLs as the two `LEGION_TEST_NATS_*` variables, keeps the server's log and stops the server on any exit.
It starts no container.

`ASSIGNED_MERGER_WAKE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps `transcript.log`, each `go test -v` output and the script's own server's `nats.log`.
The work directory under `TMPDIR` holds that server's store and `GOBIN` and each control's tree.
A pass removes it, and a failure keeps it.
The last line is the verdict, and it reads PASS only for a run that reached its end ([`lib/run-verdict.sh`](./lib/run-verdict.md)).
Exit 0 is a pass, 2 a refused input, and 1 any other failure.

On a GitHub-hosted runner, start it with `gh workflow run e2e.yaml --repo cybermonklabs/legion --ref <branch> -f script=assigned-merger-wake`.
That job sets `ASSIGNED_MERGER_WAKE_EVIDENCE_DIR` and uploads the directory ([On a GitHub-hosted runner](./github-hosted-runner.md)).
