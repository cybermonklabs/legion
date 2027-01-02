3. The approved run races decisions from the current and replaced architect. The fixture sends both writes in every round, requires a refusal for the replaced architect, and checks that only the current decision commits.
   The race runs in the top-level test, so the census replays a product patch under a `control` row.

Joined test: TestTheCurrentDecisionIsOneActionWokenOnceAndHistoryNeverPassesTheCurrentLaunch in packages/envoy/internal/dispatch/api/tests/workflow/architect_work_record_test.go, run by the part architect_decisions_test, on the fixture that the request-identity check shares (architect_decision_story_test.go). One issue, its plan decision, the decision's key and its plan event go through the race, the stopped publisher, the replay and the delivery. The decided plan's tester task then gets the earlier and the current launch.
The stop before publication is in the harness: the test runs the product outbox (outbox.New, with the server's broker, as testserver.RunTaskDependencyOutbox does) with a publisher whose first send cancels the outbox and answers unsent. A second Dispatch server on the same database answers the replay under the decision's key. The product outbox with NATS then publishes, and the test reads the wakes from the notification stream.

1. 1-joined.patch: 1.patch changes the daemon engine's message insert, which the Dispatch scenario does not run. 1-joined makes one plan write commit a second plan event with its own id (packages/envoy/internal/dispatch/api/issues/plans.go:508-511). The test counts both rows before any publisher runs.
2. 2.patch turns the joined test red where the earlier launch's pass is kept as history, so the row reuses it.
3. 3.patch turns the joined test red in the first round of the race, so the row reuses it.
