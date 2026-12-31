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

Run these cases after staging includes the Codex worker change and the daemon release that supports it, and after the prerequisite staging cases pass.
Use the staging account, issue scope, release and scoped commands supplied by the architect.
Use the operator controls provided through the hand-run `staging.yaml` workflow and its runbook.
The release must give Codex its task through native `dispatch start-task` and retain the durable Codex rows that show the command and its reply.
It must give each issue a Pod-owned disk and allocate a new disk for a planned Pod replacement.
The durable conversation lives outside the worker Pod and must be reachable after replacement.
Set `STAGING_RUN_TARGET=staging` and configure the [staging runner](staging-run.md) with an isolated repository whose name ends in `-staging-sandbox`.
Bind `DISPATCH_SESSION_ID` to the staging broker credential that creates issues and can read native v1 and v2 records.
Put Bun and the selected Lean toolchain on `PATH`.
Use the Dispatch client from the same checkout with its workspace dependencies installed.
If `STAGING_RUN_DISPATCH_BIN` selects a bundle, it must support staging issue observation v1.
The runner checks that capability before it creates an issue.
Supply the scoped fault executable, the worker's `codex-recovery-checkpoint` command and the independent readers below.
The offline checks exercise local stand-ins for these deployment services.

```sh
./scripts/e2e/codex-recovery.sh --release "$SELECTED_CODEX_RELEASE" --run-dir "$NEW_PRIVATE_EVIDENCE_DIRECTORY"
```

The command runs all four cases by default.
Use `--case agent`, `--case launcher`, `--case container` or `--case replacement` to run a single case.
The three in-place cases may run separately on the same release.
Use a new evidence directory for each invocation.

## Read the evidence

The agent, launcher and container cases require the intended component to restart on the same Pod and disk.
An independent reader verifies that the unfinished Lean file is uncommitted before interruption and reads its bytes again under the edit hold before the first resumed write.
The replacement case requires a clean worktree before interruption, the exact checkpoint bytes and commit on the owned remote branch, and recovery of that commit on a new Pod and disk.
It reports loss of unpushed scratch only when the resumed disk read establishes its absence.

Keep the evidence directory private.
Each passing case writes `result.json` with the observed identities and completion.
Exit 1 reports a failed recovery check, and exit 2 reports an unconfirmed result.
`fault-restoration.json` records whether the controller confirmed removal of the issue's fault and edit hold.

The driver supplies `--recovery-hook` to the staging runner's `create` and `cleanup` commands for its own staging issue.
The hook records the create request before Dispatch receives it, verifies the stop fence, and authorizes cleanup of that issue's refs.
The staging runner requires an authorization for the exact stopped issue and event sequence before it closes an owned pull request or deletes an owned branch.
Its cleanup receipt records the authorized sequence.
After a confirmed stop, cleanup may retry the ref operations while the issue remains stopped.
If the issue reopens, the command reports that state and refuses another stop.
The driver retains each native workflow status and revision a controller reports, even when another read in the same capture fails.
An issue read and a workflow read at the same revision must agree before cleanup can proceed.
When the controller sees a newer revision than the capture's event page, cleanup must confirm that revision against the native event feed before it can stop the issue.
The final workflow census checks the dense event history against the cleanup receipt and the events and revisions already observed during cleanup.
Each stopped workflow observation must agree with the completion already verified from the event history at that revision.
The workflow must reach the newest observed revision before the driver writes a passing result.
If a cleanup reply is lost after the ref operations finish, the driver keeps the original receipt and verifies the newer issue history before the census.
After a lost stop reply, a retry at a newer sequence checks the dense event history for a completed stop and any subsequent reopen.
Retrying the same fence requires a read started after the 660-second Dispatch write and lease window.
Cleanup permits three write-capable turns and two ref-only turns per case.
Each cleanup turn shares one 180-second deadline across the runner, its hooks, and the stop and ref operations.
The runner checks the remaining time before each write and before it saves the cleanup receipt.
Runner calls have up to five additional seconds to reap their leaders.
Each native reconciliation read has a 30-second limit.
The driver defers interruption signals during fault restoration and cleanup.

When a create reply is lost, the command checks for one untouched issue whose first event proves that this session created the exact journaled title.
An empty list may precede a late commit, so reconciliation reads through the 660-second window.
The credential-bound Dispatch Unix proxy supplies native v2 workflow and candidate list reads, including any continuation headers.
The command checks that it can bind a local proxy socket before creating an issue.
The proxy's short socket path is independent of the evidence directory.
An unproved create reports exit 2 without issuing a second create or attempting guessed cleanup.

## Adapter contract

Before issue creation, `FAULT preflight CASE RELEASE` and `CONTROLLER --preflight --release RELEASE --case CASE` each return one object with `protocol: "codex-recovery-v2"`, `release` and `case`.
They first check the selected release, independent reader access, the scoped fault and edit hold and the disk contract for the case.
Fault preflight also checks that repeating `off` is safe.
If an adapter uses a Unix socket, preflight checks that endpoint as well.
Keep the endpoint in a short private path independent of the evidence directory.
If an adapter preflight fails, the driver retains its output in a private diagnostic beside the requested run directory and prints the diagnostic's path.

`FAULT arm|wait|interrupt|release|off CASE ISSUE RELEASE FILE` operates on the specified issue only.
`arm` installs `codex-recovery-checkpoint FILE` for that worker before admission.
At the initial checkpoint, the command blocks for the three in-place cases and records readiness before allowing the old turn to end for replacement.
The resumed launch waits at the same hold until the first independent file read and `release`.
`wait` takes `before`, `resumed`, `completed` or `later` and returns `{session}` as a capture hint.
`interrupt` and `release` also take `POD GENERATION LAUNCH GATE_ID` and fence their actions to these values.
`interrupt` returns `{id}` for the scoped action.
The fault and readers must leave task delivery and conversation resumption to the release.
Keep all fault clients in their invocation's process group so the driver can terminate that group.

`off` withdraws the exact fault and hold idempotently.
Return zero once the controller confirms their absence and confirms that a delayed request cannot rearm them.
The driver tries up to three times before cleanup and once afterward if removal remains unconfirmed.
Each try has a 30-second limit and up to five seconds to reap its leader.
Retries before cleanup wait five seconds between tries.
Private fault logs preserve diagnostics.
A successful issue cleanup can leave fault restoration unconfirmed.
The issue stop executable may read status and must confine changes to the supplied fenced backlog write.
Keep its writers in the runner's process group.

`CONTROLLER --issue ISSUE --label PHASE` returns one object with protocol, issue, case, release, phase, runtime and workflow.
Runtime observations include the issue, program, Pod and persistent volume claim identifiers, the volume owner, process and container identities, generation, workflow run, launch ordinal and native turn.
Read workflow attempts and their original task keys, native launch bindings and report receipts from Dispatch.
The authored task is `recover` and its native key is the workflow slot key, such as `b-recover` or `default/recover`.
After cleanup, the driver reads the closed task slots from Dispatch and checks the complete issue event feed between two reads of the same workflow revision.
The transcript reader returns `{entries: [...]}` of the raw durable Codex rows for `--session`.
Keep the previous entries in order, including `session_meta`, the successful task reply and the native start and end of each turn.
Include the `dispatch start-task` response or its matching `write_stdin` poll with the returned instructions.
The resumed `task_started` must follow the entries captured before interruption.

Bind the file, hold, origin and scratch readings to the issue, Pod, disk, generation and launch.
A file reading supplies `path` and `bytes_b64`.
Use `present: false` and `bytes_b64: null` only for verified absence.
Report read errors as unavailable.
Read the pre-interruption worktree inventory independently of the worker and report the changed paths as `worktree_changes`.
For the in-place cases, include each untracked file and each path whose worktree bytes differ from the corresponding file in `HEAD`.
The checkpoint path must appear in that list.
For replacement, the inventory includes staged and unstaged changes, including file-mode changes, and must be empty.
For replacement, also read the checked-out head and read `repo`, `ref`, `commit` and file bytes from the exact remote branch before interruption.
Scratch is `FILE.unpushed` on the issue disk.
Read the actual final Lean file and the durable completion in the `completed` and `later` captures.

The hold's `id` and `held_at` identify the continuous hold that precedes interruption.
The `read_at` and resumed `writer_at` ordinals come from that hold, which records writer admission before the resumed process can edit.
Both reads show zero writes since checkpoint.
The resumed `interruption` record binds the scoped action ID, exact old target, old and new runtime scopes, observed result and reference to an independent native observation.
Observe the intended process exit or container restart directly.
For replacement, include the completed native round and `external_disruption` from the old Pod's termination and audit records.
