# v-experiment (and its twin v-experiment-combined): notes
Check words read at v165 in the approved check words. Nothing is struck: every fault in the task
belongs to a sentence of the approved NEGATIVE_CONTROL.
The approved negative control names five observations over seven faults. Four faults are an input
that a mapped test already plants, and the test refuses or detects it there; three ask for a
product behaviour that no test plants, so each of those three has a patch.
The map file of each check holds a row for fault 5 with runner `none` and the target
`case not found by name in the sources: default/later_revision_merged=true`. That row is wrong (the
case exists, under the name Go prints) and must be deleted when the rows of `rows.tsv` go in.
- Fault 1 (disable the experiment in the seeded run; incorrect assignments): existing case.
  `TestARandomExperimentDrawsEachIssueFromItsSourceAndRunsItAsItsGroup/enabled=false` runs the same
  four seeded issues with no experiment declared, requires that no issue holds a row of the
  experiment, and requires the comparison with the expected assignments to fail
  (`disabled experiment made %d draws and the expected assignments comparison gave %v`). No patch.
  That test is not in the check's map yet, so it also gets a treatment row.
- Fault 2 (structural change in a fixed group changes the task shape): existing case.
  `TestFixedPlanOnlyTheDefaultWorkTextCanChange` submits, in each fixed group, a version whose
  implementer task drops `merges`, and requires Dispatch to refuse it
  (`the assigned plan structure cannot change`, 400 PLAN_INPUT) and the selected work to stay. No patch.
- Fault 3 (owner-alone issue run through the default implementer): patch `3.patch`. No test plants a
  default implementer; the daemon routes the owner's task. The patch drops the owner-to-architect
  identity in `taskAgentIdentity`, so the owner-alone implementation is launched as a separate
  implementer instead of the issue's architect.
- Fault 4 (require independent attestation for owner-alone): patch `4.patch`. The patch drops the
  owner-alone waiver in the merge gate's independent-pass item, so the gate asks the owner-alone
  group for an independent pass.
- Fault 5 (deliver a different revision, a successor of the accepted head): existing case.
  The case the map calls "not found by name in the sources" does exist: the subtest name is built
  with spaces (`fmt.Sprintf("%s/later revision merged=%t", group, later)`), which Go prints as
  `later_revision_merged=true`. The `later=true` arm commits a successor of the accepted head,
  pushes it to the pull request, requires the gate to refuse it, merges it, and requires the merge
  to deliver no attempt. No patch, and no new test is needed.
- Fault 6 (ignore the direct result): patch `6.patch`. The patch drops the architect's own results
  from the standing results of a branch check, so the direct pass on the deployed build no longer
  permits the verified close.
- Fault 7 (launch an extra tester): existing case.
  `TestFixedExperimentGroupsCloseAfterTheArchitectChecksTheDelivery` adds a `check-delivery` task of
  role tester to each fixed group's plan after the delivery, requires Dispatch to refuse it, and
  compares the launches before and after the refusal, the direct pass and the close. No patch: the
  product change that would let that task in is the same one fault 2's existing case already
  refuses.
