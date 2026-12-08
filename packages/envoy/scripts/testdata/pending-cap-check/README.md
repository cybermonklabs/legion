# Pending cap parser inputs

`pre-paging-health.json` is the `commit` and `fleet_commit` read from production `/healthz` at 2026-12-08T10:51:13Z.
That build is on main without the broker client's explicit page traversal.
A successful HTTP answer is not evidence of reader compatibility.

The shell test reads request-line captures from `scripts/e2e/lib/testdata/pending-relay-predicate/` rather than copying them.
Their README records their origin.
The test constructs its other rollout and plan documents in its temporary directory; those are synthetic, not production captures.
Its git adapter models a clone that holds the captured old commit, so a shallow CI checkout does not need to fetch unrelated history.
The adapter delegates every other git operation to the real git executable.
The test also checks identical-commit ancestry through real git.

`capture` writes real-process documents for external review; no fixture here is presented as a substitute for that run.
