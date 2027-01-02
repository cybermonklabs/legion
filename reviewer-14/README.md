Tests and scripts of reviewer-14 for cybermonklabs/legion#21032 (INFRA-10507, task private-answer). Approved at e128a6c1.

- `*_probe_test.go`: `stress`, `replaced` and `mixed` go into `packages/envoy/internal/dispatch/github`, `later` into `packages/envoy/internal/dispatch/api/tests/github`.
- `r3.py`, `r4.py`, `r5.py`: run them in `packages/envoy` with the tests in `/tmp`. Each takes parts of the repair out and runs the tests.
- `cleanup.sql`: the statements for the migration of `unused-writes`.
- `review.md`: the review as submitted.
- Cluster runs: 20270102T021405Z-2a59b0ea19d3-22c2, 20270102T022750Z-2a59b0ea19d3-f39a, 20270102T035630Z-49807fcd3dd5-0ba7.
