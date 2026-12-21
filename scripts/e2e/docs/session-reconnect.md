# session-reconnect.sh

Run one reconnect fault against one running session with a real model gateway:

```sh
SESSION_RECONNECT_EVIDENCE_DIR=<absolute-evidence-directory> \
  LEGION_OMP_PATH=<pinned-omp-executable> \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  LEGION_E2E_MODEL_BASE_URL=<gateway-messages-endpoint> \
  LEGION_E2E_MODEL_KEY_FILE=<gateway-key-file> \
  bash scripts/e2e/session-reconnect.sh --end heartbeat-stopped --state idle
```

Both `--end` and `--state` are required.
The driver accepts only members of `w4Runs()` in `packages/daemon/internal/daemon/w4_runs_test.go`.
The script contains no second run catalog and never turns a missing or misspelled selection into a passing empty run.
`--rig-check` alone instead runs `TestTheRigsNATSOutageHoldsItsClientPortAndStartsAgainLive`.
It verifies that stopping the whole NATS server leaves its client port reserved and that the server starts live again on the same ports and store.
It cannot be combined with a case selection or base mode.

## Inputs

Use Linux with go, git, jj 0.38 or later, awk, tar, python3 and bun after `bun install --frozen-lockfile` at the checkout root.
`LEGION_OMP_PATH` names the pinned executable from `.omp-pin`.
`LEGION_TEST_PG_DSN` names an isolated loopback PostgreSQL that the rig may create databases on, never the live sessions database.
The gateway key may instead come from `LEGION_E2E_MODEL_KEY_COMMAND`, an Oh My Pi key command.
The library uses `ANTHROPIC_BASE_URL` when `LEGION_E2E_MODEL_BASE_URL` is unset.
`LEGION_E2E_MODEL` selects the model, and `LIVE_RIG_TEST_TIMEOUT` sets the driver's timeout, normally 90 minutes.
`LEGION_E2E_NATS_BIN` can name an installed nats-server; otherwise the library installs its pin.
`SESSION_RECONNECT_EVIDENCE_DIR` is required and receives every retained evidence file.
No storage destination is built into the script.
A hosted stand-in is not this proof: the script and driver both require the gateway.

The script exports `MODEL=gateway`, `LEGION_E2E_W4_RUN=<end>-<state>` and `LEGION_E2E_CHECKOUT_ROOT` pointing at the head checkout.
`lib/live-rig.sh` retains its subreaper, process marks and teardown contract.
The [rig guide](../../../packages/daemon/internal/daemon/RIG.md) describes the listener and grants pins, model routing and isolated environment.
In an issue pod, run from a clone of the intended head under `TMPDIR`, not the shared working copy.

## Cases

Invoke each case separately in each state:

```sh
bash scripts/e2e/session-reconnect.sh --end listener-outage --state idle
bash scripts/e2e/session-reconnect.sh --end listener-outage --state wait
bash scripts/e2e/session-reconnect.sh --end nats-outage --state idle
bash scripts/e2e/session-reconnect.sh --end nats-outage --state wait
bash scripts/e2e/session-reconnect.sh --end heartbeat-stopped --state idle
bash scripts/e2e/session-reconnect.sh --end heartbeat-stopped --state wait
bash scripts/e2e/session-reconnect.sh --end heartbeat-hung --state idle
bash scripts/e2e/session-reconnect.sh --end heartbeat-hung --state wait
bash scripts/e2e/session-reconnect.sh --end renewal-unanswered --state idle
bash scripts/e2e/session-reconnect.sh --end renewal-unanswered --state wait
```

Give each invocation its own evidence directory.
The listener outage holds requests unanswered for ten minutes.
The NATS outage stops the entire server for ten minutes.
The stopped-heartbeat seam stops the first timer without disabling the watchdog's replacement timer.
The hung-heartbeat seam accepts the next registration connection and leaves it unanswered for ten minutes.
The renewal case hands a local enrollment to the real shim and leaves its first renewal unanswered at a local stand-in broker.
No stored deployment enrollment is used.

Messages are published every 30 seconds for 15 minutes, with a two-minute final arrival allowance.
Delivery is required from three minutes after both services answer again, or six minutes after the stopped or hung heartbeat begins.
The session must remain the same, hold its role, read live and receive every required message exactly once.
An ended or replaced original launch is missing same-process evidence, even if the daemon resumes the same logical session; the driver reports `original-launch` rather than accepting that replacement.
A wait run must stop waiting on its first numbered message.
The listener outage also checks the session's NATS connection id and registration cadence.
Afterward the driver suspends the claim and watches past the watchdog window for an unwanted registration.
The real fault and observation windows cannot be replaced by a shortened run.
Use the untagged `go test ./internal/daemon -run '^TestW4'` reader and judgment rows for the short loop.

## Base controls

Add `--base-commit <rev>` to one selected case to measure the base's plugins against the same head driver and pinned listener:

```sh
bash scripts/e2e/session-reconnect.sh --end heartbeat-stopped --state idle --base-commit <base>
bash scripts/e2e/session-reconnect.sh --end heartbeat-stopped --state wait --base-commit <base>
```

The revision must exist in the head checkout's git object store.
The script extracts it with `git archive` into scratch, applies only `session-reconnect-base-seam.patch`, refuses a patch that does not apply and installs its dependencies.
`LEGION_E2E_PLUGIN_ROOT` selects that extracted tree's plugins.
The head checkout remains `LEGION_E2E_CHECKOUT_ROOT`; swapping that variable to the base would also swap unrelated driver build inputs.

The script compares production daemon and Envoy paths between the base and head, excluding tests, fixture data, `internal/testenvoy`, Markdown and build metadata.
Go module and workspace definitions remain production inputs; changelog fragments do not.
When they differ it uses the caller's `LEGION_E2E_W4_BASE_LEGION`, if supplied, or builds the base's `cmd/legion` and supplies that path.
The driver chooses this binary for the shim before admitting the claim; the rig's daemon executable remains the head's.
`base.txt` records the base sha, fault patch sha256, plugin tree, shim selection and supplied binary path.
Its `shim-input` is `supplied` when the prebuilt base CLI was selected, `unnecessary` when production sources match and D3 selected the head shim, `built` for a fallback base build, or `not-supplied` when matching production sources need no base binary.
`base-production-diff.txt` retains the comparison that chose the shim.
The scratch plugin tree is removed on exit; a fallback-built base shim and its build log remain in the evidence directory.
Before the shared rig starts, the entry script's EXIT trap owns that scratch tree.
The script then hands the tree to the rig as its work directory, so the rig removes the base plugins before its final verdict.
The base must emit no `envoy-watchdog:` line.

A base failure is not converted to success.
The script keeps the driver's raw nonzero exit status, outcome and violation lines.
The caller must check that each stopped-heartbeat control failed at `delivery`, not at setup or a missing dependency, and record every end the measured base did not survive.

## Reusing built artifacts

Build the head's tagged driver once with the resource limits and build serialization the host requires:

```sh
GOGC=20 GOMAXPROCS=2 go -C packages/daemon test -c -tags e2e -o <artifacts>/driver ./internal/daemon
```

Set `LIVE_RIG_PREBUILT=<artifacts>` for subsequent case invocations.
That directory must also hold `envoy-listener` and `grants.json`, built and checked at the pins using the commands in `lib/live-rig.sh`.
Where that listener tree supplies `fixturebuckets`, also include that binary, built from the same tree: the rig uses it to create the copied buckets before the listener starts.
An older pinned listener whose tree has no provisioner creates its own buckets and needs none in the bundle.
The library checks both programs' embedded revisions and clean-tree bits and the grants' revision before using them.
Do not rebuild an unchanged driver for each end.
Base mode changes neither these head artifacts nor the listener and grants pins.

`LEGION_E2E_W4_BASE_LEGION` optionally names a prebuilt base CLI and requires `--base-commit`.
Build it once from a clean Git checkout or worktree of that exact base, with the output outside the source tree:

```sh
env -u GOWORK GOFLAGS= go -C <base-checkout>/packages/daemon build -buildvcs=true -o <artifacts>/base-legion ./cmd/legion
```

The script requires an executable file whose Go build information names `github.com/sjawhar/legion/daemon/cmd/legion`, `vcs.revision` equal to the resolved base commit and `vcs.modified=false`.
It retains that build information in `base-legion-build-info.txt`.
An invalid supplied binary is refused with exit 2 before dependency installation or a model run, even when matching production sources would make it unnecessary.
A valid supplied binary does not override D3: matching production sources still select the head shim and the script removes `LEGION_E2E_W4_BASE_LEGION` from the driver's environment.
With no supplied input the existing archive, fault seam, dependency install and conditional base build remain unchanged.

`LEGION_E2E_W4_CIPHER_BINARY` optionally names the real Cipher executable for `renewal-unanswered` cases.
Build it once from a clean Git checkout or worktree of the proof's head, with the output outside the source tree:

```sh
env -u GOWORK GOFLAGS= go -C <head-checkout>/packages/envoy build -buildvcs=true -o <artifacts>/cipher ./cmd/cipher
```

`newW4PodEnrollment` requires an executable file whose Go build information names `github.com/sjawhar/envoy/cmd/cipher`, `vcs.revision` equal to `HEAD` in the actual proof checkout and `vcs.modified=false`.
It logs the selected path and revision before the claim starts; an invalid input fails the fixture before any model turn and never falls back to a build.
Without this input the fixture still builds the checkout's real `cmd/cipher`.
This is a head harness executable in both base and head modes; it does not select the source of the shim or change the renewal fault.
Other ends do not use it.

Use absolute artifact paths when the producer and proof run from different directories.
With these two inputs, `LEGION_E2E_LEGION_BINARY`, `LIVE_RIG_PREBUILT` and an installed `LEGION_E2E_NATS_BIN`, case invocations need no Go compilation.
The base plugin archive, fault seam and dependency installation still run for each base invocation.
The build-info checks assume a trusted Go producer and immutable artifacts; the caller must retain and check the complete selected artifact tuple and hashes.
Neither input contains a token or secret.

## Outcomes and evidence

The script ends with one standalone call to the shared proof library.
The library's EXIT cleanup ends marked processes, removes its work directory, writes the status and outcome evidence, then prints `session reconnect e2e: PASS in <n>s (evidence: <dir>)` or `session reconnect e2e: FAIL at <check> after <n>s (evidence: <dir>)`.
A metadata write failure prevents PASS and makes an otherwise successful run fail at `evidence`.
A setup refusal exits 2; a failed run keeps a completed driver's nonzero status, while proof validation, wrapper or teardown failures after a status-0 driver remain nonzero.
`driver-exit-status.txt` contains the actual driver status, recorded when its pipeline returns, or `not-started` when no status was collected.
The latter includes setup failures and a signal that stopped the run before the driver returned.
The library records this value directly, not by rereading the asynchronously written transcript.
`outcome.txt`, written when `proof.log` exists, retains step outcomes and every violation; `proof.log` retains their full context.
The driver appends observations immediately to `w4-<end>-<state>.results`, so an interrupted run keeps earlier readings.
Raw session-list bodies, `/connz`, the transcript and pane stderr remain beside the daemon and NATS logs in the caller's evidence directory.
Each head run retains the original session launch's generation and pane path.
After that launch's shim finishes cleanup, `watchdog-stopped-log` retains its actual watchdog lines and `watchdog-stopped` records the terminal line's session, child PID, generation, restart count and duration.
The driver requires one terminal transition for that session and launch, with no later watchdog line; a replacement launch cannot supply it.
Read times of watchdog stderr are observation times, not timestamps of the underlying transition.
Only front-clock registration completions can establish that an answered registration followed the injected stop boundary.
Keep raw evidence private and copy only sanitized minimal fixtures into public testdata, with the producing revision, command, run and configuration.
