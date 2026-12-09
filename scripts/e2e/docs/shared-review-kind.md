# shared-review-kind.sh

Proves `c53-review-workspace`: a real reviewer starts in the ordinary writable issue workspace, uses normal development tools, and distinguishes recorded-commit evidence from local edits.
The earlier restricted-reader proof does not satisfy this check.
This proof changes no App, credential, repository rule, service authorization or verdict-publication rule.

```sh
gh workflow run e2e.yaml --ref <branch> -f script=shared-review-kind
gh workflow run e2e.yaml --ref <branch> -f script=review-head-relaunch
```

Run both at the same pushed head.
The second script retains the whole-daemon stale-head delivery and relaunch proof; the first exercises the actual runtime tools.
A local invocation on an eligible amd64 Linux host is `bash scripts/e2e/shared-review-kind.sh`.
It needs Docker, Go, Git, Python 3, kubectl, curl, jq, zstd, tar with `--zstd`, and tmux.
The existing `e2e.yaml` surface installs tmux and builds the branch head's worker image.
No strace packages, native-debugger capability, new workflow or privilege exception are needed.

The script creates and deletes its own kind cluster through `lib/kind-sandbox.sh`, with Agent Sandbox and gVisor.
Every kubectl call names that cluster's kubeconfig and context.
`LEGION_E2E_IMAGE`, when supplied, must be a worker image by digest whose `org.opencontainers.image.revision` label equals the checkout's full source commit.
Otherwise the script resolves the worker image tag for that commit.
The script loads the image once into the kind node and checks that revision before launching pod roles.
It records the node's full `crictl inspecti -o json` output, the roles container's actual imageID, pod JSON/YAML, and `legion version` separately from the tmux runner-host evidence.
The proof remains `dispatch_only`: a merge checkout does not have a corresponding head worker image.

## The two runtime arms

`TestSharedReviewerInTmuxLive` runs on a private real tmux server, with the real worker-shim and the runtime's `Spawn` and `Resume`.
It reads the pane agent's cwd and environment from `/proc`, then runs every tool observation through `sharedReviewCommand` with those captured values.
It retains the agent's session registration, actual argv and resume report.

`TestSharedReviewerInKindLive` launches the architect, implementer and reviewer of one issue in a real gVisor issue pod.
The script makes fixture commits as the implementer and runs reviewer commands through `as_role`/`as_role_reading` in `lib/role-namespaces.sh`'s role namespaces.
Those commands inherit only the actual agent's captured environment and cwd, not the script's ambient environment.
Generation 2 uses the runtime's `Resume` with the session the first agent recorded.
The test-owned agent resolves that session id itself through the normal `ResumeByAgent` route and refuses a different or absent record.
The driver keeps its worker stream alive until the script's final `done` handshake, after every reviewer observation.
Ending it earlier would prevent the resumed shim from starting its agent.

The agents are stand-ins, not model sessions.
The pod stand-in records the real launch arguments and retains a test-owned session record before sleeping; it never connects to the placeholder session database.
Initial-launch store answers and credentials are also stand-ins.
The runtimes, role-init, workspace, worker image, Git wrapper, shell, Python, pdb and namespace boundaries are real.
No native ptrace-debugger or real-model conversation proof is claimed.

## Shared fixture and verifier

Both arms execute `scripts/e2e/testdata/shared-review/proof.sh` and compare their observations with the same `verify.py`.
There are no independent tmux/pod acceptance implementations.
The ordinary Python fixture `review_program.py` defines `advance(value)` and the named unittest `review_program.ReviewProof.test_local_edit`.
The base adds zero, recorded A adds one, B adds two, and the reviewer edits the working source to add three.
The local test expects `advance(7) == 10`.

Each fresh/resumed evidence directory holds these observations:

| Evidence | Required comparison |
| :--- | :--- |
| `task`, `environment`, `cwd`, `head.*` | Explicit workspace, recorded head/base, source, image, arm, stage and session; actual starting cwd equals `LEGION_WORKSPACE`; ordinary `git rev-parse HEAD` equals the task's recorded commit. |
| `python.*`, `pdb-availability.*` | Python and standard-library pdb availability observed separately in the actual reviewer environment. |
| `tracked.*`, `edited.py`, `untracked.*`, `status.*`, `local-diff.*` | Ordinary tracked/untracked writes and reads; Git exposes both edits and the source change. |
| `configure-diff.*`, `diff-config.*`, `external-diff.*`, `external-marker` | Normal test-owned global Git configuration selects the external diff, ordinary `git diff --ext-diff` executes it and produces its marker and output, and reviewer-only global/system configuration suppression fails. |
| `recorded-file.*`, `committed-diff.*`, `recorded-run.*` | Ordinary `git show` reads the recorded original and base-to-head `git diff` identifies the committed change, separately from local edits and output. |
| `build.*`, `named-test.*`, `local-run.*` | `python3 -m py_compile review_program.py`, the named unittest and execution all use the same edited program, and source hashes before and after each command bind their outputs to those edited bytes. |
| `pdb-input.txt`, `debugger.*` | Real `python3 -m pdb review_program.py` stops at the explicit source-line breakpoint `review_program.py:5`, evaluates local `value` as 7, steps over the addition, evaluates it as 10 and continues to the program's output, and the verifier requires pdb's ordered breakpoint/frame reports and evaluations, not exit status or fixture logging. |
| `provenance` | Build, named-test, debugger and output claims name the local source hash and actual checkout base while `reviewed` names recorded A or B, and attributing those results to the untouched recorded source fails. |
| `worktree-*`, `worktrees.*` | Ordinary `git worktree add --detach` under the reviewer's `TMPDIR`, HEAD at the recorded commit, a successful scratch write, unchanged issue-workspace edit, and ordinary Git removal of that test-owned worktree. |

Every observed command retains its exact command, stdout, stderr and status.
A missing observation or unexpected command failure is an infrastructure diagnostic, not negative-control proof.
The debugger input is `break review_program.py:5`, `continue`, `p ('before', value)`, `next`, `p ('after', value)`, `continue`, `quit`.
Its transcript must contain the real breakpoint and the 7-to-10 local transition in that order.

Only after the verifier proves that the issue edit survived the scratch worktree does the test-owned workflow replace and commit its own program as B with normal `git add`/`git commit`.
It never uses a private index or `commit-tree` to leave the checkout behind, nor resets or cleans unrelated files.
The next reviewer launch must have actual HEAD B, the same base/workspace, and the same recorded session.
Both stages retain their task, launch, session and verifier evidence.

## Four isolated failure controls

The tmux driver runs each control in a separate real runtime fixture; the pod arm needs no extra worker image for them.
Each executes the same observation program and verifier as the positive runs.
The verifier's control mode requires exactly the intended diagnostic code and no other failed invariant.
A setup, compile, missing-agent, command or debugger failure cannot substitute for it.

| Named tmux subtest | Injected behavior | Required diagnostic |
| :--- | :--- | :--- |
| `neutral-cwd` | A test-owned launcher prefix (`cd <temporary directory> && exec`) starts the agent outside the repository while `LEGION_WORKSPACE` still names the workspace, as the removed neutral-directory launch did; it is a behavior-equivalent injection, not the removed `ReviewerStartDir` code; `/proc` captures the actual agent's wrong cwd before any normal shell navigation. | `C53_CWD` |
| `reviewer-git-filter` | A test-owned Git wrapper refuses `--ext-diff` (exit 97, `reviewer git: --ext-diff is not permitted`) and delegates every other command to ordinary Git, as the removed reviewer-only filter did; it is a behavior-equivalent injection, not the removed `docker/git` branch, which exited 2 with its own message; the verifier accepts only this fixture's exact refusal and status with the configured-command marker missing, and any other command failure stays an infrastructure error. | `C53_EXTERNAL_DIFF` |
| `actual-B-recorded-A` | The normal fixture workflow commits B before launching a real reviewer whose task and launch record still say A. | `C53_HEAD` |
| `edited-output-attributed-to-A` | The reviewer really edits, builds, tests, debugs and runs the program, but its report claims those outputs came from untouched recorded A, which the verifier compares with the observed source hashes and output. | `C53_PROVENANCE` |

Neither control reruns the removed code itself.
A normal round still fails on any nonzero external diff or missing marker, so the removed filter would fail the positive proof too.

These controls alter only test-owned launch/tool/report behavior.
They do not disable credentials, shared service authorization, sandbox controls or leak checks.

## Launcher namespace regression

The script compiles the launcher test binary on the hosted runner and runs these existing tests in the throwaway issue pod's namespace-capable roles container:

- `TestAReviewerRoleReadsTheRecordedHeadInTheIssueWorkspace`

- `TestTheReviewersLaunchCommitGitRunsInTheRolesOwnUserNamespace`

- `TestAReviewerFirstOnANewVolumeReachesItsLaunchCommitGitWithNoScratch`

Each must print its own `--- PASS` line, checked with `lib/go-tests-passed.sh`.
A namespace skip does not count.
No new job, namespace exception or privilege is added, and these tests must not run in a Legion development pod or a builds Job.

## Durable result

`SHARED_REVIEW_EVIDENCE_DIR` defaults to a fresh directory under `TMPDIR` and is retained and printed.
It holds the transcript, `source-revision`, worker image metadata, tmux positive/control observations and agent reports, pod fresh/resumed observations and session arguments, both driver logs, the launcher namespace log, `legion.yaml`, and the pod manifests.
On failure the cluster helper also retains cluster diagnostics.
The final success line is `shared review kind e2e: PASS in <n>s (evidence: <dir>)`, exit 0, only after the final handshake and actual driver PASS lines.
The separate `review-head-relaunch` result remains required at the same source revision.
