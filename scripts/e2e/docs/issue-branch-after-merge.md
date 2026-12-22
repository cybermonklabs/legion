# issue-branch-after-merge.sh

- `issue-branch-after-merge.sh`

  an issue's branch row once the issue's pull request has merged, driven against the whole daemon booted with `dispatch_url` at the real Dispatch server this checkout builds, over a PostgreSQL the caller names and a `nats-server` of the run's own, with GitHub's `acme/widgets` a real bare git repository whose refs the daemon's branch rows read and write, each implementer's workspace a colocated jj clone of it, and each completion the `legion` tool's `handoff_complete` as the plugin makes it, with the real `findHandoffReport`:
  an issue whose own pull request merged into main and whose branch was deleted has no branch made again when its task starts again, and the completion at the merged head is taken;
  an issue whose pull request merged into another issue's branch keeps its own branch, and the completion there is refused `HANDOFF_NO_PULL_REQUEST`;
  a next change whose branch is missing has it made at the head of the base its merge went into.
  No GitHub, no cluster

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [LEGION_E2E_NATS_BIN=<nats-server>] bash scripts/e2e/issue-branch-after-merge.sh     # → "issue branch after merge e2e: PASS in <n>s", exit 0
```

The live proof that the daemon's branch row makes no `legion/<KEY>` for a run whose record holds the issue's own merge, and makes the branch of a next change at its base, read on a real origin and through the plugin's own completion.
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

The driver boots the whole daemon on the owner's rig (`seededOwnerStepsRig`, of [`owner-steps.sh`](./owner-steps.md#owner-stepssh)) over four issues of one project of the run's own, each at admitted with no design gate.
Before the boot it builds each arm's history, on origin with git in the bare repository (`githubtest.GitRepo`) and in the daemon's store:
the first issue's pull request squash-merged into main as GitHub squashes, a new commit of the same tree on main whose parent is main's head before it, its branch deleted and `refs/pull/<n>/head` kept at the pull request's head, and the record of that pull request merged into main;
the second issue's pull request merged into the fourth issue's branch with a merge commit, its own branch kept at the pull request's head, and the record of that pull request merged into the fourth's branch (`MergedIntoIssueBase`);
the third issue's pull request squash-merged into main and its branch deleted as the first's, and the record of the issue as the start of a next change leaves it (`StartNextChange`): generation 2, its next change open there, the merge its branch starts from and the merge snapshot naming that pull request, and no pull request row.
Each arm then gives its issue a plan, one task `a` of the implementer then the tester, and opens its gate, which starts the issue's task: the first step's start queues the issue's branch row, and the implementer's start waits for it.
The first two arms send the issue architect's design report before waiting for work.
The third seeds the original work-start receipt and checks that the next change uses it instead of a new report.
The branch row has settled once the implementer's task is delivered and the outbox holds no unfinished `issue_branch` row of the issue.
Each completion is one run of `scripts/e2e/issue-branch-after-merge.ts` under bun as the implementer's session, with its report, in the shell an omp session runs a program in (`DISPATCH_HOST=omp`, `DISPATCH_SESSION_ID`, `DISPATCH_URL`, `DISPATCH_TOKEN`, with `LEGION_ISSUE` and `LEGION_WORKSPACE`): the plugin's own daemon client runs `executePhaseOp`, with `handoffReport` the real `paneHandoffReport` and `branchHead` the real `findPushedBranchHead`, as `packages/pi-legion/extensions/legion.ts` composes them, and prints the completion the reporter built beside the daemon's answer as one line of JSON.

| step | driven by | read back as |
| :--- | :--- | :--- |
| `arm-one-no-branch-after-own-merge-completion-at-merged-head-taken` | the first issue's plan and gate; once the branch row settled, a colocated `jj git clone` of origin standing on the merged head as the plugin tells an implementer whose branch GitHub deleted (`git fetch origin +<head>:refs/tags/legion-merged/<KEY>`, `jj git import`, `jj new <head>`), `jj git fetch`, and the plugin's completion with an implement report naming that head | origin holds no `legion/<KEY>`; the completion carries the merged head as `commit` beside the report; the daemon takes it, and the issue moves into `testing` |
| `arm-two-merge-into-another-issue-refused` | the second issue's plan and gate; once the branch row settled, a clone with `jj git fetch` and `jj new legion/<KEY>@origin`, and the plugin's completion with a report naming the merged head | `legion/<KEY>` still on origin at the merged head; the completion carries that head as `commit`; the daemon refuses it `409 HANDOFF_NO_PULL_REQUEST`, and for three seconds the issue stays in `implementing` |
| `arm-three-next-change-branch-at-base` | the third issue's plan and gate at its generation 2 | `legion/<KEY>` on origin at main's head, read at the same moment, which the step prints beside the merged head |

What the proof stands in for lies outside the branch's path and the completion's:
the broker is a native `nats-server`;
GitHub's REST API is the daemon's stand-in (`stepRecordsGitHub`), which answers each route `acme/widgets`'s bare repository serves through that repository's own handler (its read, a branch's ref read and create, a merge and a compare) and serves each of the three pull requests merged at its real head and merge commit;
the Apps' tokens are placeholders; Envoy's listener is the package's `noticeListener`;
and no agent runs: each claim is launched by the package's fake runtime and played by the driver over the worker stream.
Each merge, the deletion of a merged branch and the records the daemon keeps of them are made before the boot, origin's with git and the record's through the store, as every daemon test seeds its fixture.
`ISSUE_BRANCH_AFTER_MERGE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps the transcript, the `nats-server`'s log, the daemon's own, Dispatch's (`dispatch.log`) and the driver's output.

## The negative control, run by hand

Arm one's check fails where the daemon's branch row makes the branch again after the issue's own merge, as a branch row that does not read the issue's merge makes it.
To see it, run the same script over the head with `packages/daemon/internal/daemon/outbox.go` taken from main before this change, from a checkout whose `origin/main` is fetched.
Main before this change is the commit before main's own commit that added `recordedOwnMerge` to that file, once main holds it, and until then the main the head last merged (`git merge-base HEAD origin/main`).
So the control works the same before the change merges and after it, and on a head that changed the file in more than one commit or merged main forward.
The file is taken whole, so run the control from a head near that commit: a much later tree may no longer compile with it.

```sh
head=$(git rev-parse HEAD)
landed=$(git log --first-parent --reverse --format=%H -S'recordedOwnMerge' origin/main -- packages/daemon/internal/daemon/outbox.go | head -n 1)
before=$(if [ -n "$landed" ]; then git rev-parse "$landed^"; else git merge-base HEAD origin/main; fi)
d=$(mktemp -d "${TMPDIR:-/tmp}/issue-branch-after-merge-control.XXXXXX")
git clone --quiet --no-checkout . "$d/legion"
git -C "$d/legion" checkout --quiet "$head"
git show "$before:packages/daemon/internal/daemon/outbox.go" > "$d/legion/packages/daemon/internal/daemon/outbox.go"
(cd "$d/legion" && bun install --frozen-lockfile &&
  LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
    bash scripts/e2e/issue-branch-after-merge.sh)
rm -rf "$d"
```

The run ends `issue branch after merge e2e: FAIL at proof`, at arm one, the first arm.
Arm one's notes show origin's `legion/<KEY>` at main's tip, the commit the branch row made it at, and the line the script printed holds the reporter's refusal, `the commit this workspace stands on, <merged head>, is not on legion/<KEY>@origin: push it …`;
the test's failure, printed just before `FAIL arm-one-…`, names both.
One run of this control in a Legion worker pod ended so.
