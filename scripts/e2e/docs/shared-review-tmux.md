# shared-review-tmux.sh

Proves `c53-review-workspace` under the tmux runtime: a real reviewer starts in the ordinary writable issue workspace, uses normal development tools, and distinguishes recorded-commit evidence from local edits.
It also shows, with a real Oh My Pi in tmux, that a resumed reviewer session runs in the issue workspace at the recorded commit while the directory it was recorded in still exists ([Resume in the launch directory](#resume-in-the-launch-directory)).
This proof changes no App, credential, repository rule, service authorization or verdict-publication rule.

```sh
LEGION_OMP_PATH=<pinned omp> bash scripts/e2e/shared-review-tmux.sh
```

It needs Go, Git, Python 3 and tmux.
It also needs `LEGION_OMP_PATH`, which names the Oh My Pi that `.omp-pin` names, an executable whose help lists `--resume-in-cwd`.
Install tmux and the pinned Oh My Pi before starting the proof.
No strace packages, native-debugger capability, new workflow or privilege exception are needed.

## The driver

`TestSharedReviewerInTmuxLive` runs on a private real tmux server, with the real worker-shim and the runtime's `Spawn` and `Resume`.
It reads the pane agent's cwd and environment from `/proc`, then runs every tool observation through `sharedReviewCommand` with those captured values.
It retains the agent's session registration, actual argv and resume report.

The agents of the C53 rounds and controls are stand-ins, not model sessions.
Initial-launch store answers and credentials are also stand-ins.
The runtime, workspace, Git, shell, Python and pdb are real.
No native ptrace-debugger or real-model conversation proof is claimed.
The resume-directory stages below run a real Oh My Pi instead, with no model request.

## Fixture and verifier

The driver executes `scripts/e2e/testdata/shared-review/proof.sh` and compares its observations with `verify.py`.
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

The driver runs each control in a separate real runtime fixture.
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

## Durable result

`SHARED_REVIEW_EVIDENCE_DIR` defaults to a fresh directory under `TMPDIR` and is retained and printed.
It holds the transcript, `source-revision`, the tmux positive and control observations and agent reports, and the driver's log.
`tmux/resume-directory/<directory>/` holds one JSON file for the recording pane and for each stage, with the agent's `bash` answer, HEAD, session, `/proc` cwd and command line, its pane's command and whether the recorded directory was still there.
The final success line is `shared review tmux e2e: PASS in <n>s (evidence: <dir>)`, exit 0, only after the driver's actual `--- PASS` line.
