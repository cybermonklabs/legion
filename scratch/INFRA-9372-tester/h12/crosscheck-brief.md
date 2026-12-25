# Cross-check of a tester's planned pass verdict: INFRA-9372 at head c6fbda69d2d1b9c48e77da0e13e2e27306f037cf (PR cybermonklabs/legion#11323)

Repository: /legion/workspaces/cybermonklabs/legion/infra-9372. Read it with `git -C ... show/diff/grep <commit>` only, never the working tree.

## The checks (the bar)
Verification v36 of INFRA-9372: /legion/scratch/tmp/t9372/h12/v36.md. The five before_merge checks are c-guard, c-senders-skip, c-message-replay, c-no-route-closes and c-edge-frames. Each block has `run`, `negative_control` and the behaviour statement. v35 and v36 against v34: h12/v34.md and h12/v35.md.

## What changed at this head
`git diff 0e1fb60178f3660672e754a1bd5eda8225705f41 c6fbda69d2d1b9c48e77da0e13e2e27306f037cf`: one test file. The walk test is split into three top-level tests. The last finding was that the single walk test failed main's 60 s case cap through Bazel, at 72.2 s.

## Evidence (all under /legion/scratch/tmp/t9372/)
- Planned result texts, one run/obs/neg triple per check: h12/results/{run,obs,neg}-{guard,senders,replay,noroute,edge}.txt.
- Run-or-carry list with its independent check: h12/run-carry.md.
- c-guard by Bazel label at c6fbda69: h12/bz-s1.log and h12/bz-s2.log, and test.xml under h12/art-s1 and h12/art-s2. The clean go test run: h12/clean.log.
- c-guard controls: h12/batches/g*/run.log and <id>.section.log, h12/judge-all.txt (the four 'CHECK' lines are subtests that moved to the third test; see h12/ledger-c6f.tsv), and h12/muts/guard.json with each control's mutation and its expected rows.
- Carried checks at 0e1fb601 by label: h10/bz-{a02,b02,b04,o01,r01,l02}.log and test.xml under h10/art-*. c-senders-skip controls at 60fe69f9: h11/judge-all.txt and h11/ledger-0e1f.tsv.
- Earlier carried evidence for c-message-replay, c-no-route-closes and c-edge-frames controls, at 57e7ed01: /legion/scratch/tmp/t9372-restore/scratch/INFRA-9372-tester/h4..h8.

- Added after a first reader's cross-check: shards 8-13 in one six-label 32Gi Job at c6fbda69 (h12/bz-load6.log, test.xml under h12/art-load6), the shape of the run that failed the cap at 0e1fb601 (h10/bz-a02.log). Also an extra control k06w (control 6 run against the second walk test) at 7913ff23 (h12/batches/x1/run.log and k06w.section.log; spec in h12/muts/extra.json).
- Draft of the tester's section: h12/section-a.md.

## Planned verdict
Pass at c6fbda69. Every check passes there, by its own runs or by valid carries, and no defect stands. CI: the PR is a draft, so `ci` was skipped (run 51785554937) and judged nothing.

## Questions
1. Which behaviour that a check's statement or negative_control requires did I pass with no run that drove it, at this head or through a valid carry? Name the check and the clause.
2. Which test has a fault: it cannot fail, it is circular, a mock makes it pointless, it is a repeat, it is slow or at the wrong level, or it is flaky?
3. Is any carry unjustified by the diff since its run?

Answer with evidence (file:line, log line). At most 15 lines, most severe first, or 'none' per question. No praise, no summary.
