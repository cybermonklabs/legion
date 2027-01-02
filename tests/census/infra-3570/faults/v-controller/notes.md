# v-controller notes

- Struck: none.
- 3 (omit one event) has its own patch, the same as v-event-progress 3.patch: a park event is marked delivered but its change is never applied when the issue's own stop already holds it, while the other events of the issue go on. TestDispatchLifecycleEventsCommitWhileModelTotalsArePending fails in each subtest at event_progress_test.go:331, naming the one move that did not commit. 1.patch (all events wait for the statistics read) is a different fault.
- Historical proofs: none used.
- Existing planted cases used instead of a patch: 11 (the_later_role_left_the_repository) and 14 (control:_the_stop's_fence_removed).
- 6 and 7 are mutants on TestDispatchEventsCommitWhileModelTotalsArePending. 6.patch makes the daemon's deadline end the read as a plain cancellation; it fails at the :198 check of the deadline case (event_progress_test.go:199). 7.patch makes the daemon cancel its own read right after the request frame is written, while the worker holds the reply; the test's loop control at :185 cancels a context the test made, so the daemon-side cancel shows at the first held read, event_progress_test.go:68. 7.patch has two hunks (the daemon hands its cancel to the stream, which calls it after the write), so the cancel always follows the write. The two Expects do not match each other's failure.
- 2 uses a test outside the check's rows (TestDeliveredEndRecoveryCommitsWhileAnotherReadConsumesTheWindow), so rows.tsv has its treatment row and its control row.
