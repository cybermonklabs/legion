# round-read-full-checkout-kind.sh

This proof runs a pod update round's read of an issue workspace with `slow_command_timeout_seconds` set below what this checkout's snapshot takes.
At a commit that bounds the read by that setting alone, the read times out in its snapshot and the round keeps the pod; at a commit that gives the read a budget of its own, the read finds no work and the round replaces the pod, and the replacement's line comes at least the setting and less than 30 minutes and a sweep after the round's bound.
The run does not time the read itself: the evidence for the budget is the first commit's timeout in the snapshot against the second's clean read, on the same pod code (see [Arms](#arms)).
It runs a whole daemon, a listener built from the checkout, scratch Dispatch, NATS and PostgreSQL, and launches one issue in a real Legion Sandbox pod under gVisor on a private kind cluster.
The issue's repository is the driver's own https git origin, whose default branch holds one commit of 451,940 files in 1,393 folders, 578,480,128 bytes.
The driver is `TestThePodUpdateRoundReadsAFullCheckoutLive` in `packages/daemon/internal/daemon/round_read_full_checkout_live_test.go`, whose header says what it holds and how; its fixture, the origin, the daemon's boot and the model stand-in, is in `round_read_full_checkout_fixture_test.go` beside it.

## Steps

Each step prints `== <step>`, what it read, and `ok <step>` or `FAIL <step>: <why>`; the first failure ends the run.

1. `origin`: the driver imports the checkout into its origin with `git fast-import`, reads the counts back with `git ls-tree -r -l`, and points the issue's branch at that commit.

2. `boot-large-budget`: the daemon boots with `slow_command_timeout_seconds` at 3600 s, so that where the task send adopts the working copy, the adoption's two snapshots of the checkout pass; `pod_update_grace_minutes` is 1, the idle release off, and the sweep every 10 s.
   The store holds the issue in implementing, the owner's plan at version 1 (task a: the implementer, then the tester; task b, waiting on a: the reviewer), and the implementer's start.

3. `the-pod-holds-the-full-checkout`: the run waits up to 30 minutes each, one after the other, for the implementer's process in its pod and for the model stand-in to hold its first turn, which a commit whose task send adopts the working copy sends only once the adoption passed; the adoption's line and its time go into `report.json` where the daemon logs one, and `report.json` says where it logs none.
   Read as the implementer's worker-shim runs its commands, the pod's watchman serves nothing.
   The run then waits up to 35 minutes for the end of the CodeGraph warm-up the implementer's shim runs over the workspace, so the probes do not run beside it; its lease must be gone, and is checked again before plan version 2.
   The working copy is the whole tree (`jj sparse list` prints `.`, and 451,940 files are on disk outside `.git`, `.jj` and `.codegraph`), git tracks 451,940 files, and it is clean.

4. `probe`: the driver times the round read's snapshot, `jj log -R <workspace> -r @ --no-graph -T 'commit_id ++ " " ++ empty'`, three times as the shim runs it.
   The small setting is a third of the fastest run, in whole seconds, and at least 1 s; each run must find the working copy empty of changes.

5. `restart-small-budget`: the driver stops the daemon and boots it again with the small setting, on the same held API and worker-stream sockets.
   The implementer keeps its pod, its process generation and its held turn; no adoption, refused adoption or stale pod address is logged (at a commit with no adoption, the first two hold trivially); the snapshot is timed again.

6. `the-plan-names-a-slot-the-pod-lacks`: the driver applies plan version 2, in which task b needs nothing and has the implementer's role under a key of its own, named `implementer-2`.
   Its start waits for the pod, so the daemon opens a round over the pod whose reasons are two alone: the slot `implementer-2` that the pod was built without, and the start that waits for it.
   On the two older arms the slot alone opens the round, so the driver also takes a round whose one reason is that slot.
   Task a carries a tester step after its implementer in both versions, and version 2 adds task c, which needs a and b and joins their work with an implementer under b's key and a reviewer: `main` refuses a task that reviews with no implementer before it to prepare its branch.
   That does not change the slot the round opens over: c's implementer is `implementer-2` too, and the tester and the reviewer keep their roles' own names, which the pod was built with.

7. `the-round-reads-the-full-checkout`: the run waits up to the round's bound and 35 minutes for the round's outcome for the pod.
   Until the outcome is logged, every read of the stand-in finds the implementer's turn held, but where the replacement is already deleting the pod.
   It passes when the implementer's read found no work, the daemon replaced the pod at the round's bound and logged it within 30 minutes and a sweep of the bound, and a pod whose launchers serve `implementer-2` replaced it.
   It fails when the round kept the pod on a failed read: then the failure names whether the read timed out after the small setting in its snapshot of the checkout, and prints the read's error.

8. The script checks that the daemon registered at least one role's session at the broker.

The run ends void, exit 2, when the first probe's fastest run is under 3 s, when the second is under twice the small setting, when the replacement's line comes within the small setting of the round's bound, or when the kind volumes' directory has under 10 GB free.
A watchman that serves answers this snapshot in about a tenth of a second, so the void rules also void a run whose watchman serves.
`report.json` in the evidence holds every value the run measured: the probe runs, the small setting, the restart, the round, its outcome line and the time from the round's bound to that line.
That time is an upper bound of the read's time, since the daemon logs no start of the read; the second probe is a separate snapshot of the same checkout, measured before the round, and bounds nothing of the round's read.

## Arms

The same script and driver run at three commits, each on the worker image of its own commit:

- `fbb92462801e7ca5fd31f2348f48d6918511ab1e`, where the round's read has `slow_command_timeout_seconds` alone: the run must fail at its last step, its read timed out in the snapshot.

- `00f58e2a`, the merge that gives the round's read its own budget: the run must pass.
  Its pod code is the same as `fbb92462`'s, so it is the arm that differs from that one by the read's budget alone.

- `main`: the run must pass.

Run `fbb92462`'s arm first and record its verdict before running either other arm.
For each arm, check out the commit with this proof's changes and make that checkout's worker image available by digest.
If the image is absent, run `gh workflow run release.yaml --repo cybermonklabs/legion --ref main -f source_commit=<full-commit-sha>` and wait for its test image publisher.
Then run the script as shown below, following the [on-demand proof guide](running-proofs.md).

## What is not claimed

- The issue is created in scratch Dispatch through its API, but its daemon record, plan version 1, the implementer's claim and its phase task are seeded into the daemon's store, not made by the daemon from Dispatch and its routes.

- Plan version 2 is applied with `intake.ApplyFact` under `register_plan`'s id, as that route applies it, not through the route itself.

- The model is a stand-in that only holds the implementer's turn open, writing the answer's start at once and a ping every 15 s; what the run asserts is the daemon's and the shim's.

- `slow_command_timeout_seconds` is lowered by a restart after the first task's send: at `fbb92462` and `00f58e2a` the task send adopts the working copy, which snapshots the checkout under that setting, and a failed adoption is charged to the claim; a commit whose task send adopts nothing, such as `main`, restarts all the same, for the same procedure.

- The pod's watchman cannot serve: a read-only empty directory is mounted over its socket directory, `/var/run/legion/watchman`, every role is told a socket that nothing serves, and jj walks the tree.
  An issue pod of `legion-v30.25.4` (`bf4425b4ff86`) runs no watchman; the launcher runs one from `legion-v30.29.0` on, and with it serving the read is far faster.
  So the run measures the round's budget against the full snapshot of the tree that a pod with no watchman makes.

- The run shows the round's budget, not a deployment's timing: this checkout's snapshot on a GitHub-hosted runner is far shorter than 300 s.

## Running it

Run from an amd64 Linux checkout with Docker, kubectl, curl, jq, Git, bun, openssl, df and the head worker image available by digest, after installing the checkout's packages, which the driver packs the panes' plugins through:

```sh
bun install --frozen-lockfile --ignore-scripts
LEGION_E2E_IMAGE='<head image>@sha256:<digest>' \
  bash scripts/e2e/round-read-full-checkout-kind.sh
```

Without `LEGION_E2E_IMAGE`, the script names the head worker image of the checkout's commit.
The proof runs in a container of that image on the kind network, beside the run's PostgreSQL, with a test timeout of 190 minutes.
If `LEGION_E2E_KIND` names another kind binary, the proof uses that binary's default node image.
The kind node's local-path volumes go to `/mnt/legion-e2e`, made with sudo, on a GitHub-hosted runner, and under the run's work directory, in `RUNNER_TEMP` or `/tmp`, elsewhere.
The run creates its own kind cluster and PostgreSQL container and removes both, and its volumes, at exit.
Set `ROUND_READ_FULL_CHECKOUT_EVIDENCE_DIR` to choose the evidence directory, a fresh one: the run refuses a directory that holds `void`, `report.json` or `transcript.log` of an earlier run.
Set `LEGION_E2E_RACE=1` to build the daemon test driver with the race detector.
