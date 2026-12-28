# The tester's evidence at 78f76d80 (INFRA-9586, #12926)

Requirements: spec-v38.md, "## Requirements" (R1, R2). R1's sentence on the feedback run is proven after the merge by c-burst-load; the person who owns the parent approved that.
Checks before the merge: c-burst, c-stream, c-import, c-order in verification-md-v50.md.

| What | Where |
|---|---|
| Records to be posted | rec/*78f7* (obs = observation, nc = negative control), rec/handoff-78f7.json |
| Run list and carries | run-list-78f76d80.md |
| Every named case, with its tests | arch/78f7-pos/order-proof/summary.json and *.jsonl |
| Controls run at this head | arch/78f7-ctl-rest/order-proof |
| Controls carried from 7d289647 | arch/ctlrest-7d28/order-proof, arch/ctlcmd-7d28/order-proof; the reruns of 8 and 11: repro/c08-0f3a777d.out, repro/c11-0f3a777d.out |
| What each control edits, and the test it must fail | mk45.py, mkplan45.py |
| Two-build roll and control 27 | logs/twobuild-78f76d80.log |
| Labels: old servers, import check and controls | logs/labels-78f76d80.log |
| Whole-Dispatch cases | pod-78f7.out, repro/zz_tester_withdrawn_test.go |
| Real programs | pod-78f76d80/drive-*.out, drive-*.sh |
| Speed against main | arch/lane3, lane3/ |
| The change with its tests | clone2 (a checkout of the head); base main is d0b51664260f90f991726b06f2531f6212b1daa9 |
