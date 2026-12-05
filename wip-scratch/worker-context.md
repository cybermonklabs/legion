# Shared context for every coding worker of INFRA-7846

## The work

Issue INFRA-7846 of cybermonklabs/legion: "CI setup steps fail only for a fault that persists, each within a time limit of its own".
Read these three files first; they are the contract:

- The plan: `/legion/scratch/tmp/infra7846-impl.NH1miS/plan-v13.md` (work items W0 to W12, section 3 test rows, section 4 inventories, fetch paths and shapes, section 5 the proof of each check, "Plan checks" with the architect's decisions D1 to D11).
- The spec: `/legion/scratch/tmp/infra7846-impl.NH1miS/spec.md` (R1 `r-setup`, R2 `r-step-limit`, the Design).
- The checks: `/legion/scratch/tmp/infra7846-impl.NH1miS/verification.md`.

Where the plan and the code disagree, the code and a command's output are the facts: say so in your report.
D11 binds: no job's `timeout-minutes` (or `JOB_TIMEOUT_MINUTES`) rises in this change.

## The workspace

- The one workspace is `/legion/workspaces/cybermonklabs/legion/infra-7846` (jj, colocated git). Start every shell command with `cd -- /legion/workspaces/cybermonklabs/legion/infra-7846 &&`. Use absolute paths in file tools.
- The working copy sits on this issue's commits, which hold a merge of `main` (#6900, the branch this work started from, merged into `main` as 2dcdc1fc; the pull request's base is `main`). The plan names `c49a397a`, an earlier head of #6900 (only `install-omp`'s action and a Go test differ), and `6fe28d84`, a commit of `main` that both descend from. Both commits are in the local git store: `git -C /legion/workspaces/cybermonklabs/legion/infra-7846 show c49a397a:<path>` works.
- The 7-day reading runs in the background into `$TMPDIR/step-limits-2026-12-04T17:00:00Z`: never write there, and do not change `read`'s request keys or cache layout.
- Comments added to `.github/workflows/ci.yaml` are only `# why: .github/ci-notes/<file>.md#<anchor>` pointers, never prose (decision D10 as updated, dispatch://INFRA-7846/comment/4a2c905d-4414-4aa9-abae-439301ef4aeb): `ci.yaml` has about 2,000 bytes left, shared with other issues.
- Make no commit, no `jj` command that rewrites history, no push, no GitHub write, no Dispatch write. Reads of GitHub with `gh api` are allowed (the implement App's budget is shared: keep reads few).
- Do not create another workspace or worktree inside the workspace. Scratch goes under a `mktemp -d "$TMPDIR/…"` directory of your own (`$TMPDIR` is `/legion/scratch/tmp`, on the issue's volume); never under `/tmp` or your home. Delete only what you made, by its exact path.

## The pod

- Every role of the issue shares one memory limit. Never run a whole test suite, `go test ./...`, a whole Postgres package, `make -j`, or a browser suite. Run each shell harness you add or change by name: `.github/scripts/<name>.test.sh`. Python is 3.13 with PyYAML 6. There is no Docker, no `strace`, no `skopeo`, no `crane` in the pod.
- Tools you may need: `jq`, `yq` (mikefarah v4), `gh`, `git`, `curl` 8.14.1, `go`, `bun`, `uvx`.

## The repository's rules for this change

- Read `/legion/workspaces/cybermonklabs/legion/infra-7846/AGENTS.md` and `.github/ci-notes/README.md` before you touch a workflow. The public repository names no private infrastructure. A `run:` body of more than 10 lines is a script under `.github/scripts/`, but for a job with no checkout or a credentialed release job (`check-release-credentials.sh`). A derivation goes to `.github/ci-notes/<file>.md` behind one `# why:` line; a value's own arithmetic stays on its line. Every workflow file stays below 64,000 bytes (`check-workflow-files.sh`); `ci.yaml` (60,168 bytes) takes only limits and script calls (decision D10).
- A step that reaches `.github/scripts/gh-read.sh` and has a `timeout-minutes` sets `STEP_TIMEOUT_MINUTES` equal to it (`check-workflow-files.sh`, rule 6).
- A new harness is registered as `ci_job_reads.py` and the gates under `.github/ci-gates/` show (see `.github/ci-gates/test.gh_read_test.py` and the pooled steps of `.github/workflows/ci-job-test.yaml`), and `.github/scripts/check-ci-filters.sh` must pass.
- Every new tracked path needs a `quality-class` in the root `.gitattributes` (the `lint` job refuses a path with none); check how neighbouring files are classed.
- Guides and notes use semantic line breaks (one sentence per line).
- Tests follow `docs/testing.md`. A test checks behaviour, not the code's own text.

## The checks you run before you report

Run each that your change can reach, from the workspace root, and paste each command with its exit status and the tail of its output into your report:

- `SHELLCHECK_OPTS=--severity=warning go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12 -shellcheck='uvx --from shellcheck-py@0.11.0.1 shellcheck' -verbose` (when a workflow changed)
- `.github/scripts/check-workflow-files.sh`
- `python3 .github/scripts/check-workflow-secrets.py`
- `.github/scripts/check-ci-filters.sh`
- `python3 .github/scripts/ci_citations.py` (a path in a comment or a note is written in backticks as `<path>#<anchor>` whose anchor text the file holds, and is not followed by a code span)
- each harness you added or changed, by name, and `uvx --from shellcheck-py@0.11.0.1 shellcheck --severity=warning <each shell file you changed>`.

## Your report

- What you changed, file by file, and what you did not do of your item and why.
- Each command above with its result.
- Each place where the plan was wrong or unclear and what you did.
- Leave the working copy holding only your item's changes; remove every file you made outside it.
