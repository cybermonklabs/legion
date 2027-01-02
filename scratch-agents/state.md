State of the task agents at 05:12Z on 2 January. This directory is not part of the change: start from the parent of this commit.

- Done, each in a commit below this one: agents-lists, agents-table, agents-writes, agents-reads (passed: the store's inventories, marks, checks/marks, loadtest, and the named tests of api/tests inbox, conversations, access, rest). The tests of api/tests/sight and cmd/dispatch-seed were still running.
- Next: the timing (zz_timing_test.go.txt goes to internal/dispatch/api/inbox, ZZ_DIR holds the old-*.sql), then agents-leave (merge main and #22160, `python3 leave.py <t1>` from packages/envoy with the key fill test in $TMPDIR/ag), gazelle, the push of the task branch, the remote runs, the join with #11493, the pull request.
- two_builds_agents.py runs beside rig.py of the attachment infra-10516-tester-drives-tar-gz: PYTHONPATH=src python3 src/two_builds_agents.py <older> <head> [control].
