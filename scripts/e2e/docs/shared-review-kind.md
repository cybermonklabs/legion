# shared-review-kind.sh

Proves `c53-review-workspace`: a real reviewer starts in the ordinary writable issue workspace, uses normal development tools, and distinguishes recorded-commit evidence from local edits.
It also shows, with a real Oh My Pi in tmux and in an issue pod, that a resumed reviewer session runs in the issue workspace at the recorded commit while the directory it was recorded in still exists ([Resume in the launch directory](#resume-in-the-launch-directory)).
This proof changes no App, credential, repository rule, service authorization or verdict-publication rule.

```sh
gh workflow run e2e.yaml --ref <branch> -f script=shared-review-kind
gh workflow run e2e.yaml --ref <branch> -f script=review-head-relaunch
```

Run both at the same pushed head.
The second script retains the whole-daemon stale-head delivery and relaunch proof; the first exercises the actual runtime tools.
A local invocation on an eligible amd64 Linux host is `LEGION_OMP_PATH=<pinned omp> bash scripts/e2e/shared-review-kind.sh`.
It needs Docker, Go, Git, Python 3, kubectl, curl, jq, zstd, tar with `--zstd`, and tmux.
It also needs `LEGION_OMP_PATH`, which names the Oh My Pi that `.omp-pin` names, an executable whose help lists `--resume-in-cwd`.
The existing `e2e.yaml` surface installs tmux and that Oh My Pi, which it names to the script as `LEGION_OMP_PATH`, and builds the branch head's worker image.
No strace packages, native-debugger capability, new workflow or privilege exception are needed.

The script creates and deletes its own kind cluster through `lib/kind-sandbox.sh`, with Agent Sandbox and gVisor.
Every kubectl call names that cluster's kubeconfig and context.
`LEGION_E2E_IMAGE`, when supplied, must be a worker image by digest whose `org.opencontainers.image.revision` label equals the checkout's full source commit.
Otherwise the script resolves the worker image tag for that commit.
The script loads the image once into the kind node and checks that revision before launching pod roles.
It records the node's full `crictl inspecti -o json` output, the roles container's actual imageID, pod JSON/YAML, and `legion version` separately from the tmux runner-host evidence.
The proof remains `dispatch_only`: it runs the worker image of its checkout's own commit, which e2e.yaml's `head-worker-image` job builds for a dispatch at a branch's head, and which the nightly's `main` may not have yet.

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

The agents of the C53 rounds and controls are stand-ins, not model sessions.
The pod stand-in records the real launch arguments and retains a test-owned session record before sleeping; it never connects to the placeholder session database.
Initial-launch store answers and credentials are also stand-ins.
The runtimes, role-init, workspace, worker image, Git wrapper, shell, Python, pdb and namespace boundaries are real.
No native ptrace-debugger or real-model conversation proof is claimed.
The resume-directory stages below run a real Oh My Pi instead, with no model request.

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

## Resume in the launch directory

Every Oh My Pi resume the runtime makes carries `--resume-in-cwd` right after the session it names.
These stages show with a real Oh My Pi that a resumed reviewer session runs in `LEGION_WORKSPACE` at the recorded commit while the directory it was recorded in still exists.
No stage sends a prompt, so no model is asked anything.
No stage opens the database that `OMP_SESSION_SQL_DSN_FILE` names: each Oh My Pi keeps its sessions as files under a home of the proof's own, whose profile names one model at a port nothing listens on.

Two recorded directories are used.
The retired review clone is the path `workspace.ReviewLocation` names, where an earlier build kept the reviewer's own clone.
The former workspace is the ordinary workspace path of another owner and repository for the same issue, `acme-former/gadgets`.

### In tmux

The subtest `real-omp-resume-directory` of `TestSharedReviewerInTmuxLive` runs the Oh My Pi that `LEGION_OMP_PATH` names in real worker-shim panes, with no stand-in.
Each recorded directory gets a rig of its own, and the directory is a detached worktree at A that stays for the whole subtest.
A real reviewer pane records the session there, through a test-owned launch prefix that is setup and not evidence.
The prefix starts the pane's Oh My Pi in the recorded directory, under `--session-id` with an id the test makes.
Oh My Pi writes no session file before its session holds a message, and no stage sends a prompt, so a launch with no session word would leave nothing to resume; one started under `--session-id` writes the file as it starts.
For the former workspace, the launch also names the other repository, whose workspace it is.
The agent's own `bash` command (`pwd -P; git rev-parse HEAD`) and `get_state`, sent over the worker stream, give its directory, HEAD and session, and `/proc` gives its cwd and command line.
The session must be the test's id, and after the pane is suspended the session file must name the recorded directory.
No registration is read, since a real Oh My Pi with no plugin makes none.
Each stage below resumes the pane before it through a runtime with no recording prefix.

| Stage | Launch | Required |
| :--- | :--- | :--- |
| `control-without-resume-in-cwd` | the runtime's `Resume` by the recorded file, through a launch prefix that removes `--resume-in-cwd` from the command | The agent runs in the recorded directory, and its pane's command still holds the option. |
| `resumed-by-file` | the runtime's `Resume` by the recorded file | The agent runs in `LEGION_WORKSPACE` at A in the recorded session, and its command line follows `--resume=<file>` with `--resume-in-cwd`. |
| `resumed-by-id` | the runtime's `Resume` by the session's id, which the runtime resolves to the file | The same as `resumed-by-file`. |

Every stage also requires that the recorded directory still exists.
The control runs first, so it reads the session as it was recorded.
The script requires each stage's line `PASS resume-directory <directory> <stage>:` in the tmux driver's log.

### In the issue pod

The stage `pod-resume-directory` runs the worker image's own Oh My Pi as the reviewer, through `scripts/e2e/testdata/shared-review/real-omp.sh`.
The driver's agent wrapper runs it only for a launch whose `spec.Env` names it in `LEGION_E2E_REAL_OMP`; every other launch keeps the stand-in.
The wrapper drops the two `--extension` plugin roots, since no daemon of this proof would take their registration, and keeps the runtime's own argument list beside it.
Its home is in the fixture's directory under the reviewer's `TMPDIR`.

As setup, which is not evidence, the implementer makes the former workspace on the volume with `git worktree add --detach` at A, and the evidence records whether that role could.
The reviewer makes the retired clone's path under its own generation's cover of the reviews directory.
The reviewer's role shell then records one session in each directory with the same wrapper, home and environment, under `--session-id` with a fresh id, for the reason the tmux recording names one.
Each stage is the runtime's `Resume` by the session's id with `ResumeByAgent`, the one resume form a pod with no session database can make.
The driver waits for the resumed Oh My Pi to answer `get_state` on the worker stream before the script reads, as the reviewer, the agent's `/proc` cwd and command line and `git rev-parse HEAD` in its directory.

| Stage | `--resume-in-cwd` | Required |
| :--- | :--- | :--- |
| `former-workspace-control` | removed by the wrapper | The agent runs in the former workspace, at A. |
| `former-workspace` | passed on | The agent runs in `LEGION_WORKSPACE` at B, the recorded commit, with the option after the session. |
| `retired-review-clone` | passed on | The agent runs in `LEGION_WORKSPACE` at B. |
| `retired-review-clone-without-option` | removed by the wrapper | The agent runs in `LEGION_WORKSPACE` at B. |

Every stage also requires that the runtime's argument list, as the wrapper kept it, holds `--resume-in-cwd` after the session, and that the former workspace is still at A.
In the pod the retired clone's resume runs in the workspace with or without the option.
Every role's role-init covers the reviews directory with an empty filesystem of its own generation, so no later reviewer can see the directory the session names, and the stages require that it does not.
So the pod's negative control is the former workspace, and the tmux subtest runs both negative controls.

### The unsupported route

The stage `pod-unsupported-route` shows once what a resume does into a kept pod that cannot show its Oh My Pi takes the option.
A runtime whose contract is one below the `task-branch-adoption` entry makes a second issue pod, `REVIEW-2`, on a worker stream of its own, so that pod's template records a maker below the known-support threshold.
That contract is below the floor the daemon now runs at (`one-call-completion`), and a pod kept in that window, until its update round replaces it, still reaches the sandbox refusal this stage shows.
This stage uses the issue's own branch and no merged heads, so being below the task-branch and workspace-merged-heads entries holds no launch.
The driver then restarts the daemon as a later release on another worker image would.
That runtime and its stream end, so the pod's launchers and shims dial again, and a runtime with the daemon's own contracts listens at the same address, configured on the same image under another reference.
It must read the pod as made below the entry on another image.
Every reviewer launch of this stage runs the wrapper as a test double of an Oh My Pi that lacks the option: it exits on `--resume-in-cwd`.
As setup, the reviewer records one session in the pod's workspace and one in its former workspace.

For each of the two sessions, the runtime's `Resume` by its id must answer `runtime.ErrResumeDirectoryUnknown`, the error the supervisor answers with a fresh session of the cause `resume-directory-unknown`.
It must start nothing: the reviewer's worker-stream connection, its agent's pid and its generation stay as they were.
The kind driver runs no supervisor, so it then makes the Spawn that `startFresh` makes in its place itself: the same spec, with no resume field and `InPlaceOfResume` set.
That fresh agent must answer `get_state` and run in the workspace at its HEAD, and neither its command line nor the runtime's argument list may name a resume or `--resume-in-cwd`.

## Launcher namespace regression

The script compiles the launcher test binary on the hosted runner and runs these existing tests in the throwaway issue pod's namespace-capable roles container:

- `TestAReviewerRoleReadsTheRecordedHeadInTheIssueWorkspace`

- `TestTheReviewersLaunchCommitGitRunsInTheRolesOwnUserNamespace`

- `TestAReviewerFirstOnANewVolumeReachesItsLaunchCommitGitWithNoScratch`

- `TestAReviewerRoleInitWhosePreparationFailsEndsItsProcessesBeforeItReturns`

The failed-preparation test checks that no child remains when role-init returns its setup error, including a child that ignores SIGTERM, in PID-namespace and microVM modes.
It also checks cleanup when the shim cannot start.

Each must print its own `--- PASS` line, checked with `lib/go-tests-passed.sh`.
A namespace skip does not count.
No new job, namespace exception or privilege is added, and these tests must not run in a Legion development pod or a builds Job.

## Durable result

`SHARED_REVIEW_EVIDENCE_DIR` defaults to a fresh directory under `TMPDIR` and is retained and printed.
It holds the transcript, `source-revision`, worker image metadata, tmux positive/control observations and agent reports, pod fresh/resumed observations and session arguments, both driver logs, the launcher namespace log, `legion.yaml`, and the pod manifests.
The resume-directory evidence is in three places.
`tmux/resume-directory/<directory>/` holds one JSON file for the recording pane and for each stage, with the agent's `bash` answer, HEAD, session, `/proc` cwd and command line, its pane's command and whether the recorded directory was still there.
`pod/resume-directory/` holds the directories and setup answers, whether the implementer could make the former workspace (`former-workspace-make`), whether the reviewer's mkdir of the retired clone reached the volume, and, for each stage, the driver's launch line, the agent's `/proc`, its HEAD, the runtime's argument list as the wrapper kept it, and the verdict.
`pod/unsupported-route/` holds the second pod's JSON, its setup answers, and, for each session, the driver's refusal line with the error, the agent's `/proc` before and after the refusal, and the fresh agent's `/proc`, HEAD, argument list and verdict.
The pod driver's log holds each launch line and the runtime's reading of the second pod's maker and image.
On failure the cluster helper also retains cluster diagnostics.
The final success line is `shared review kind e2e: PASS in <n>s (evidence: <dir>)`, exit 0, only after the final handshake and actual driver PASS lines.
The separate `review-head-relaunch` result remains required at the same source revision.
