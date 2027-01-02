# v-cluster-room negative control

The joined test is `TestAFullClusterHoldsEachIssuesPodUpdateUntilItsOwnBoundAndChargesNoAgent` in
`packages/daemon/internal/daemon/podupdate_room_scenario_test.go`. It follows one project with a full cluster on
real Dispatch, the controlled runtime and the daemon's own sweep, supervisor and store. The story runs in the
parent body; each checkpoint is a named subtest, so a fault fails the checkpoint it breaks and the driver can
name it.

The test and these rows stand on the cluster-room branch of the product (head 69e12515); they hold only once
that branch lands.

## Checkpoints

- A start the runtime refuses for the cluster's room charges the agent nothing: `a_refused_placement_charges_the_agent_nothing` (line 295). The claim state and the captured log name the boundary, class, code and cause (lines 295-333).
- Only a temporary runtime failure is retried: `only_a_temporary_failure_is_retried` (312).
- The sixth runtime failure in a row reaches the controller once: `the_sixth_refusal_in_a_row_reaches_the_controller_once` (354).
- A failure of the agent's own is still charged: `a_failure_of_the_agents_own_is_charged` (383).
- A start that works clears the run of failures: `a_start_that_works_clears_the_run_of_failures` (424).
- A permanent runtime failure ends the claim with no retry: `a_permanent_failure_ends_the_claim_without_a_retry` (443).
- No update round opens while a pod waits for room, and the log says who waits, why, since when and until which limit: `no_round_opens_while_a_pod_waits_for_room` (466).
- Waits that are not the cluster's room do not hold an update: `a_wait_that_is_not_the_clusters_room_does_not_hold_an_update` (527).
- A round that ends under the hold leaves its pod, frees its task and tells the roles: `a_round_that_ends_under_the_hold_leaves_its_pod_and_frees_its_task` (569).
- Room that returns opens a fresh round, and a full cluster withdraws it again: `room_that_returns_opens_a_fresh_round_that_a_full_cluster_withdraws_again` (613).
- A hold survives a daemon restart and does not run down while the project is paused: `a_hold_survives_a_restart_and_does_not_run_down_while_the_project_is_paused` (666).
- The first pod is replaced at its own bound while the cluster stays full: `the_first_pod_is_replaced_at_its_own_bound_while_the_cluster_stays_full` (699).
- The second pod keeps its own bound, and that bound changes no other hold: `the_second_pod_keeps_its_own_bound_and_leaves_every_other_hold_alone` (731).

The launch route under the hold and a round that expires under it are shown by the second treatment row,
`TestARoundAtItsEndIsWithdrawnWhileAPodWaitsForRoom` in `podupdate_capacity_test.go`, because the fleet rig of
the joined test binds no launch gate.

## Faults

Each patch carries its own `Fault:` and `Expect:` lines. Each was run with its patch (the named checkpoint red
at the expected line) and without it (the whole test green), in one remote job at the commit that added them.

1. A refused placement is charged as a launch failure: the refused-placement checkpoint fails.
2. A round that ends under the hold replaces the pod anyway: the checkpoint of the ended round fails, with a replacement counted.
3. The start of a hold lives only in memory, so a restart starts it again. Right after the restart the store still holds the old start; the fault shows when the first pod's bound comes and no fresh round opens, because the hold began again. So its row names the first-bound checkpoint.
4. The active time of a hold also runs while the project is paused: the restart and pause checkpoint fails, since the requests a second before the bounds open rounds.
5. All pods of the project share one hold that starts with the first pod: the restart and pause checkpoint fails, since the second pod's hold starts at the first pod's time.
6. The gate ignores the bound, so the hold never ends: the first-bound checkpoint fails.
7. The gate never holds an update: the no-round checkpoint fails, with a round opened.
8. The hold writes no log: the no-round checkpoint fails, with no log line.

## Not shown

Controls for the waits that are not the cluster's room (a young refusal, a pod of another project, a volume
that is missing, unbound or held by another pod) have no rows. Four patches were tried at the first census
commit. With the young-refusal and the missing-volume faults, the runtime keeps counting the pod as waiting for
room, and the test's sync on that count, in the parent body, runs out before the checkpoint runs. The
project-filter fault had no effect, since a second check of the pod's project repeats it, and the in-use-volume
fault had no effect either (cause not traced). These controls need a sync that does not read the count under
test, and patches that reach every check on their path.
