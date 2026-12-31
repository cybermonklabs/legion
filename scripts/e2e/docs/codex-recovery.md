# Codex recovery

[`codex-recovery.sh`](../codex-recovery.sh) verifies recovery on a selected Codex staging release.
It creates a distinct issue for each case through the [staging runner](staging-run.md).
The test checks that Codex receives the original task, resumes the same conversation and completes the task once.
Lean checks the completed proof.

## Run

From the repository root, run the offline checks with local stand-ins.

```sh
./scripts/e2e/codex-recovery.sh --self-test
```

For staging, use the release and account selected for Codex acceptance after the prerequisite staging cases pass.
All four cases require a Codex release with issue disks owned by their Pods.
A release that retains Sandbox-owned Codex disks across Pod replacement cannot pass these cases.
Set `STAGING_RUN_TARGET=staging` and configure the staging runner's target, transcript reader, controller reader and issue stop command.
Use an isolated repository whose name ends in `-staging-sandbox`.
Bind `DISPATCH_SESSION_ID` to the staging credential that creates issues.
Put Bun, Python 3 and the selected Lean toolchain on `PATH`.
Set `CODEX_RECOVERY_FAULT` to the absolute path of the issue-scoped fault adapter.
The [executable](../codex-recovery.sh) defines the adapter calls and the evidence that each reader must return.

```sh
./scripts/e2e/codex-recovery.sh --release "$SELECTED_CODEX_RELEASE" --run-dir "$NEW_PRIVATE_EVIDENCE_DIRECTORY"
```

The command runs all four cases by default.
Use `--case agent`, `--case launcher`, `--case container` or `--case replacement` to run a single case.
Use a new evidence directory for each invocation.

## Read the evidence

The agent, launcher and container cases require the intended component to restart on the same Pod and disk.
An independent reader checks the unfinished Lean file before the interruption and again under the edit hold before the first resumed write.
The replacement case requires a new Pod and disk and recovery of a checkpoint already verified on the remote branch.
It reports loss of unpushed scratch only when the resumed disk read establishes its absence.

Keep the evidence directory private.
Each passing case writes `result.json` with the observed identities and completion.
Exit 1 reports a failed recovery check, and exit 2 reports an unconfirmed result.
`fault-restoration.json` records whether the controller confirmed removal of the issue's fault and edit hold.

The test records the stopped issue before the staging runner cleans up refs.
After a confirmed stop, cleanup can retry work on owned refs while the issue remains stopped.
If the issue reopens, the test reports that state and refuses another stop.
When a stop reply is lost, the test checks the owned issue's event history before it retries at a newer sequence.
If early fault removal stays unconfirmed, the test tries once more after cleanup returns or raises.
