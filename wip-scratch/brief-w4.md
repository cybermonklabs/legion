# W4: `gh_read`'s ladder by answer, and every git network read through it

## Target

Plan item W4 (plan-v13.md, section "W4. `gh_read`"), with section 3's R1 rows that name `gh-read.test.sh` and the 13 harnesses, and section 4.4's rows for `gh_read`'s statuses and callers.
Files in scope: `.github/scripts/gh-read.sh`, `.github/scripts/gh-read.test.sh`, `.github/scripts/gh-read-stand-in.py`, a new fixture directory `.github/scripts/testdata/gh-read/` (with `README.md` naming each capture command), the 13 caller harnesses W4 names and their stand-ins, each git network read site W4 lists (workflow steps and scripts), `release-push.sh` (a new subcommand for `release_publish`'s git fetch) and its test, `check-release-credentials.sh` only if its test needs the new call, `.github/scripts/step-limits.py`'s `fetches` tables (each converted git site now maps to `gh_read`), the gates of any harness whose subjects change, and the header of `gh-read.sh`.
Not in scope: `registry_read` and `gh_read_registry_answer` (W5 adds them), step limits (W9).

## Facts you need

- The `gh run list` 404 stderr is captured at `/legion/scratch/tmp/infra7846-impl.NH1miS/fixtures/gh-run-list-404.stderr`; its command is in `CAPTURES.md` beside it. Copy it to `.github/scripts/testdata/gh-read/gh-run-list-404.stderr` and write its command in that directory's README.
- `dispatch-browser-run-reads.test.sh` needs `strace` (its lines 175-177), which the pod lacks: change its counted cases as W4 says, run its other checks you can, and say in your report that its verdict comes from CI's `test / test`.
- Each step that comes to reach `gh-read.sh` and has a `timeout-minutes` sets `STEP_TIMEOUT_MINUTES` equal to it; a step that reaches it with no `timeout-minutes` yet gets its limit in W9, so leave it (`check-workflow-files.sh` must still pass).
- A clone through `gh_read` empties its target first, inside the retried command.

## Acceptance

- Every case title of W4's "Cases of `gh-read.test.sh`" and "New cases" exists as a `case:` line and passes: `.github/scripts/gh-read.test.sh`.
- Each of the 13 other harnesses passes by name in the pod (`dispatch-browser-run-reads.test.sh` aside, as above), each changed count as W4 lists it, and each passes its old cases that W4 keeps.
- The negative control: with the head's `gh-read.test.sh` and stand-in run against `c49a397a`'s `gh-read.sh` (a copy under `$TMPDIR`), "gh_read makes one request on a permanent 404" fails with 3 requests. Paste it.
- `python3 .github/scripts/step-limits.py fetches` no longer lists any bare network `git fetch`/`git clone`/`git ls-remote` line; paste what it still lists.
- The shared context's checks pass.
