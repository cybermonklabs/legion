# W2b: the reading's join, `limits` and `audit`, with fixtures and cases

## Target

Plan item W2 (plan-v13.md lines 75-118) but its `read` bullet, which is built: the join, the identity and its alias table, the successful-run rule with its log check, `limits`, `audit`, the fixtures and every case of "Cases of `step-limits.test.sh` for the reading". Read also the spec's Design part "Step limits" (`/legion/scratch/tmp/infra7846-impl.NH1miS/spec.md`) for the fallback rules and the step-kind table.
Files in scope: `.github/scripts/step-limits.py`, `.github/scripts/step-limits.test.sh`, `.github/scripts/testdata/step-limits/` (new fixture directories and README rows), the gate `.github/ci-gates/test.step_limits_test.py` if its subjects change.
Not in scope: `pairs` (W8a), and any workflow change.

## Change

1. The join, the identity rule (W1's step key; the alias table maps an identity that changed in the window to the head's identity, each row with its reason), the leg, the unmatched records and the successful-run rule exactly as W2's bullets say, reading the cache that `read` writes. A continue-on-error step's samples are read longest first, each kept only when its job's log has no `##[error]` line from the step's `started_at` to one second past its `completed_at`; logs come through the same cached client (`gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/<id>/logs`), and only the longest few samples of such a step need one. A log that cannot be read makes its sample unknown and unused.
2. `limits --cache <dir> --end <T0>` writes the TSV that W1's `check --limits` reads (keep W1's header contract; add the columns W2 names: identity, number of successful runs, the longest one's run, job, step number and seconds, the rule and fallback used, the raw value, the rounding, the floor, the clamp, the final limit), and prints the named steps (clamped, 30-day, step-kind, same-command, 5-minute, bounded) and the unmatched records. It exits non-zero while any file is `unread`. It names the files whose steps need the 30-day read, and reads that second cache when it is given (`--cache-30 <dir>` or as you design it).
3. The bounded-step formula with its two cases from W1's `BOUNDS` table (alone: `ceil(bound/60)`; other work: `ceil((bound + 1.5 × longest)/60)`; both with the 2-minute floor; a step that does not fit below its smallest job limit less 1 is named with the smaller bounds it needs, and no job limit rises: decision D11).
4. `audit --start <t> --end <t> --cache <dir>` as W2 says (merge-group runs of `ci.yaml` in the interval; each listed step that ran, against its limit at the merge, each that ran past it, and each listed step that ran in none).
5. Fixtures: capture each run W2 lists with the three commands it gives (REST jobs, GraphQL steps, the files at the run's head) and job 143795552985's log trimmed to its step, trim each to the jobs a case uses, and write each command in `testdata/step-limits/README.md`. Keep the fixtures small. A case reads the fixtures through the same code path as a real cache (lay them out as a cache, or give the client a fixture source), never through a second parser.
6. Every case title of W2's "Cases of `step-limits.test.sh` for the reading", printed as `case: <title>`, with the numbers the plan gives (a 38-s longest gives 2, a 405-s longest gives 11, 405 s in a 10-minute job gives 9; `install-frozen-bun.sh 90` gives 4; `install-omp` gives 4; `install-zsh` gives 2; job 145070187774 gives one 9-s sample to `ci-job-daemon-go.yaml#daemon-go-race-legs` leg 4; the re-run pair of run 47269265955 gives one sample; the audit flags job 144788370169's `Install tmux` against a 5-minute limit).

## Acceptance

- `step-limits.test.sh` passes, every W2 reading case among its `case:` lines; W1's cases still pass.
- Against the small smoke cache W2a's worker left (if any) or a fresh `read` of a small window, `limits` runs end to end and prints rows; paste a few rows and the counts by rule.
- `audit` over the same small cache runs; paste its head.
- The shared context's checks pass, and the fixtures stay below 1 MB in all.
- Keep GitHub reads for the fixture capture below 400 REST calls and 400 GraphQL points.
