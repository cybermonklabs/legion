# issue-branch-after-merge.sh

- `issue-branch-after-merge.sh`

  branch preparation and handoff after a pull request merges, driven against the whole daemon booted with `dispatch_url` at the real Dispatch server this checkout builds, over a PostgreSQL the caller names and a `nats-server` of the run's own, with GitHub's `acme/widgets` a real bare git repository, each implementer's workspace a colocated jj clone of it, and each completion the `legion` tool's `handoff_complete` as the plugin makes it, with the real `findHandoffReport`:
  an issue whose own pull request merged into main and whose branch was deleted gets no offer to recreate the branch on retry, and the completion at the merged head is taken;
  an issue whose own pull request merged into another issue's branch keeps its existing branch, and the completion at the merged head is taken;
  a next change whose branch is missing has it made at the head of the base its merge went into.
  No GitHub, no cluster

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/issue-branch-after-merge.sh     # → "issue branch after merge e2e: PASS in <n>s", exit 0
```

`bazel test //scripts:issue_branch_after_merge_test` runs the script whole on inputs that its target declares ([`lib/proofs.bzl`](./lib/proofs.md#libproofsbzl)), so it builds nothing and uses no network.
The prerequisites below are those of a run by hand.

It runs on any Linux host with `go`, `git`, `jj` 0.38 or later (the daemon's boot refuses to start without it, and the workspaces are jj's), `awk`, `bun` (after `bun install` at the checkout's root) and `python3` (for [`lib/loopback-dsn.py`](./lib/loopback-dsn.md#libloopback-dsnpy)) — no Docker, no cluster, no GitHub, no deployed Dispatch.
`LEGION_TEST_PG_DSN` is required and names the PostgreSQL the daemon migrates and runs on;
the driver also creates Dispatch's own database on the same server and drops it on exit, so the DSN's role must be allowed to create and drop databases, and the server must offer the `pgvector` extension Dispatch's migrations create.
That server must be this machine's: the DSN's host must be loopback, and `prerequisites` refuses one that is not with exit 2, before the driver is built and before the broker starts.
The script starts no database, and the broker is the run's own.
One run in a Legion worker pod took 222 s: 96 s building the driver, and 124 s in the driver, 4 s of them the three arms and the rest building and starting Dispatch and booting the daemon.
The four checks are [`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh)'s;
before them the script refuses a host with no `bun`, no `node_modules`, no `git` or a `jj` below 0.38 (`check_jj`), and exports `LEGION_E2E_REPO_ROOT`, the checkout the driver builds Dispatch from and runs the plugin's code out of.

| check | what it holds |
| :--- | :--- |
| `prerequisites` | `LEGION_TEST_PG_DSN` is set (the DSN itself is not printed), `go`, `awk` and `python3` are on PATH, the DSN names a loopback host ([`lib/loopback-dsn.sh`](./lib/loopback-dsn.md#libloopback-dsnsh)'s `require_loopback_dsn` reads it, and a host that is not `127.0.0.1`, `localhost` or `::1` ends the run with exit 2 before the driver is built), and a `nats-server` is named or built |
| `broker` | that `nats-server`, with JetStream, listening on a loopback address of the run's own and ready |
| `driver` | a test binary of `TestIssueBranchAfterMergeLive` (`internal/daemon/issue_branch_after_merge_live_test.go`, `-tags e2e`) |
| `proof` | the arms below, each printing what it drove and what it read back between its own `== <name>` and `ok <name>` |

The driver boots the whole daemon on the owner's rig (`seededOwnerStepsRig`, in `internal/daemon/owner_steps_rig_test.go`) over four issues of one project of the run's own, each at admitted with no design gate.
Before the boot it builds each arm's history, on origin with git in the bare repository (`githubtest.GitRepo`) and in the daemon's store:
the first issue's pull request squash-merged into main as GitHub squashes, a new commit of the same tree on main whose parent is main's head before it, its branch deleted and `refs/pull/<n>/head` kept at the pull request's head, and the record of that pull request merged into main;
the second issue's own pull request merged into the fourth issue's branch with a merge commit, its head branch kept at the pull request's head, and the record of that pull request merged;
the third issue's pull request squash-merged into main and its branch deleted as the first's, and the record of the issue as the start of a next change leaves it (`StartNextChange`): generation 2, its next change open there, the merge its branch starts from and the merge snapshot naming that pull request, and no pull request row.
Each arm gives its issue a plan with one task `a`, an implementer followed by a tester, and opens its gate to deliver the implementer's brief.
Each completion is one run of `scripts/e2e/issue-branch-after-merge.ts` under bun as the implementer's session, with its report, in the shell an omp session runs a program in (`DISPATCH_HOST=omp`, `DISPATCH_SESSION_ID`, `DISPATCH_URL`, `DISPATCH_TOKEN`, with `LEGION_ISSUE` and `LEGION_WORKSPACE`): the plugin's own daemon client runs `executePhaseOp`, with `handoffReport` the real `paneHandoffReport` and `branchHead` the real `findPushedBranchHead`, as `packages/pi-legion/extensions/legion.ts` composes them, and prints the completion the reporter built beside the daemon's answer as one line of JSON.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `arm-one-no-branch-after-own-merge-completion-at-merged-head-taken` | the first issue's plan and gate; a colocated `jj git clone` of origin standing on the merged head (`git fetch origin +<head>:refs/tags/legion-merged/<KEY>`, `jj git import`, `jj new <head>`), `jj git fetch`, and the plugin's completion with an implement report naming that head | the delivered brief does not offer to recreate `legion/<KEY>`, and origin does not hold it; the completion carries the merged head as `commit` beside the report; the daemon takes it, and the issue moves into `testing` |
| `arm-two-merge-into-another-issue-taken` | the second issue's plan and gate; a clone with `jj git fetch` and `jj new legion/<KEY>@origin`, and the plugin's completion with a report naming the merged head | the brief does not offer to prepare the branch again; the branch remains at the recorded merged head; the daemon takes the completion at that head, and the issue moves into `testing` |
| `arm-three-next-change-branch-at-base` | the third issue's plan and gate at generation 2, then the agent's branch preparation against the real origin | the brief names the base and previous merged head; origin initially lacks `legion/<KEY>`; preparation creates the branch and leaves the working copy at the base's head |

What the proof stands in for lies outside the branch's path and the completion's:
the broker is a native `nats-server`;
GitHub's REST API is the daemon's stand-in (`stepRecordsGitHub`), which answers each route `acme/widgets`'s bare repository serves through that repository's own handler (its read, a branch's ref read and create, a merge and a compare) and serves each of the three pull requests merged at its real head and merge commit;
the Apps' tokens are placeholders; Envoy's listener is the package's `noticeListener`;
and no agent runs: each claim is launched by the package's fake runtime and played by the driver over the worker stream.
Each merge, the deletion of a merged branch and the records the daemon keeps of them are made before the boot, origin's with git and the record's through the store, as every daemon test seeds its fixture.
`ISSUE_BRANCH_AFTER_MERGE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.

## Focused regression test

`TestImplementerBranchOfferAfterMerge` opens the gate through the workflow engine and reads the queued brief.
It fails if a retry offers to prepare the branch again after the task's own pull request merged, including a merge into another issue's branch.
