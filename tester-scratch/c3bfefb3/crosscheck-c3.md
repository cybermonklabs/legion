# The tester's evidence at c3bfefb3 (INFRA-9586, #12926)

Requirements: spec-v38.md, "## Requirements" (R1, R2). R1's sentence on the feedback run is proven after the merge by c-burst-load; the person who owns the parent approved that.
Checks before the merge: c-burst, c-stream, c-import, c-order in verification-md-v50.md.
The head to be recorded adds documents alone to c3bfefb3: `git -C clone diff c3bfefb3 fe67e31a`.

| What | Where |
|---|---|
| Records to be posted | rec/*-c3.draft (obs = observation, nc = negative control), rec/handoff-c3.json |
| Run list | run-list-c3bfefb3.md |
| Every named case, with its tests | arch/c3-pos/ (find order-proof/summary.json and *.jsonl) |
| Controls 1 to 9 and the window of 1 | arch/c3-ctl-a/ |
| Controls on outbox, bus and stream | arch/c3-ctl-b/ |
| Controls on cmd/dispatch, and r1 | arch/c3-ctl-cmd/ |
| Controls 8 and 11 run once more past their first failure | repro/c08c11-c3bfefb3.out |
| What each control edits, and the test it must fail | mk45.py, mkplan45.py; the failure each must show: judge45.py |
| Two-build roll and control 27 | logs/twobuild-c3bfefb3.log |
| Labels: old servers, import check and controls | logs/labels-c3bfefb3.log |
| Whole-Dispatch cases | pod-c3bf.out, repro/zz_tester_withdrawn_test.go |
| Withdrawal, then a reconnect, with its control | repro/cut2.out, repro/cut2.sh, mut-cut2/, arch/c3-ext/ |
| Role render and pool floors | arch/c3-ext/ |
| Real programs | pod-c3bfefb3/drive-*.out, drive-*.sh; the roles' second run is drive-roles2.out |
| Real listeners | pod-listener-c3bf.out, drive-listener.sh |
| The change with its tests | clone2 (a checkout of c3bfefb3); base main is 956c17e6dbd847cacaae3bb50b6a9a1aae581d3a |
