# W9: the limits on every step

## Target

Plan item W9 (plan-v13.md, "W9. The limits on every step"), with W2's bullet on bounded steps (decision D11) and the Departures section's point 1 (each step's line holds its own arithmetic; one `# why:` per file; in `ci.yaml` no arithmetic comment).
Files in scope: every workflow file under `.github/workflows` that holds an `in` step, `.github/scripts/check-workflow-secrets.py` and `check-workflow-secrets.test.sh` (D3, D7), `.github/ci-notes/release.md` and `release.yaml`'s comments (moved to fit), new `.github/ci-notes/step-limits.md`, `step-limits.py`'s `BOUNDS` (rows the reading shows missing) and `ALIASES` (rows its "no head step" notes show), and whatever `check-workflow-files.sh` needs (`STEP_TIMEOUT_MINUTES`).

## Inputs

- The reading's TSV: `LIMITS_TSV` (path given in your task), written by `step-limits.py limits` over the 7-day cache `$TMPDIR/step-limits-2026-12-04T17:00:00Z` (T0 = 2026-12-04T17:00:00Z) and the 30-day cache where it was needed. Its `#` lines name each step by rule (clamped, 30-day, step-kind, same-command, 5-minute, bounded) and the unmatched records.
- Never write into the caches. If you change `step-limits.py` in a way that changes a computed limit (a `BOUNDS` row, an alias), run `limits` again from the caches into a file of your own (`limits` reads the cache and makes no call; a `log` read it lacks it fetches through `gh`, which is allowed) and use that.

## Change

1. Each `in` step gets `timeout-minutes: <n>` equal to its row's limit: on the step that uses a local action, or on the step that runs the command. The arithmetic goes on the same line as a comment (`timeout-minutes: 3 # 1.5 × 98 s`), except in `ci.yaml`, where the line is bare (D10 as updated: `ci.yaml` gains only limits and its one `# why:` pointer). Each file that gets a limit gets one `# why: .github/ci-notes/step-limits.md#the-reading` line directly above its `jobs:` key.
2. A step that reaches `gh-read.sh` sets `STEP_TIMEOUT_MINUTES` equal to its limit (`check-workflow-files.sh` rule 6 finds each).
3. A bounded step (its row's rule is `bounded …`) takes its bound's limit. Where it does not fit below its smallest job limit less 1, do not raise the job (D11): make its bounds smaller until it fits (fewer attempts or a shorter window), name it with its bounds before and after in `step-limits.md`, and where that would leave no second attempt, stop and report it to the implementer instead of changing it (the implementer sends it to the architect).
4. A step that already has a `timeout-minutes` takes the computed value. A limit that the reading clamps to its job's limit less 1 is named in `step-limits.md`.
5. `private-names.yaml` steps 1, 2 and 4 (D3, D7): `check-workflow-secrets.py`'s `SCANNER_STEPS` accepts an integer-literal `timeout-minutes` on steps 1, 2 and 4 and, on step 4 only, one more `env` entry `STEP_TIMEOUT_MINUTES`, an integer literal equal to that step's `timeout-minutes`; the cases of W9 in `check-workflow-secrets.test.sh`, and the negative control (the step 4 pair fails at the parent).
6. `release.yaml` (63,613 bytes): first move comment text into `.github/ci-notes/release.md` behind `# why:` lines until the file with its limits stays below 64,000 bytes with room; no credentialed job's body moves into a script. Check `wc -c` of every file you touch; each stays below 64,000.
7. `.github/ci-notes/step-limits.md`: the rule, T0, the commands that produced the reading (`step-limits.py read --end 2026-12-04T17:00:00Z --days 7 --cache …`, the 30-day read, `limits`), a link to `step-limits-reading.md` on INFRA-7846 (`dispatch://INFRA-7846/artifact/step-limits-reading-md`), the count of steps by disposition rule, and each named step. Its heading for the `# why:` lines is "The reading" (anchor `the-reading`).
8. `step-limits.py check --limits <the TSV>` passes on the result.

## Acceptance

- `python3 .github/scripts/step-limits.py check --limits <tsv>` exits 0 at the working tree (paste its last lines).
- `.github/scripts/check-workflow-files.sh`, `python3 .github/scripts/check-workflow-secrets.py`, `.github/scripts/check-workflow-secrets.test.sh`, actionlint, `.github/scripts/check-ci-filters.sh`, `python3 .github/scripts/ci_citations.py`, `.github/scripts/step-limits.test.sh` pass.
- `wc -c .github/workflows/*` with each file below 64,000; report `ci.yaml`'s size.
- The list of named steps and the counts by rule, pasted.
