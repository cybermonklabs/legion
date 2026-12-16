// Fixed-action counterexamples on unreduced and reduced instances for the faults covered here.
// add-wait-cycle is covered only in faults_deep_test.qnt.
// Each sequence follows its instance's reduction so the actions reach the violation.
module faults_test {
  import examples.* from "./examples"
  import fault_basis(POLICY = "approved", FAULT = "start-needs", REDUCED = false, CI_FAILURES = 1) as sn from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "start-needs", REDUCED = true, CI_FAILURES = 1) as snr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "part-parent", REDUCED = false, CI_FAILURES = 1) as pp from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "part-parent", REDUCED = true, CI_FAILURES = 1) as ppr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "part-added", REDUCED = false, CI_FAILURES = 1) as pa from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "part-added", REDUCED = true, CI_FAILURES = 1) as par from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "agent-free", REDUCED = false, CI_FAILURES = 1) as af from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "agent-free", REDUCED = true, CI_FAILURES = 1) as afr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "fix-step-order", REDUCED = false, CI_FAILURES = 1) as fs from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "fix-step-order", REDUCED = true, CI_FAILURES = 1) as fsr from "./faults"
  // fix-step-order under the deeper run's reading of the reduction (deep.qnt, REDUCE_CHAINS_UNCODED):
  // fault_basis with `chains+uncoded` in place of `all`.
  import plan_form.REDUCE_CHAINS_UNCODED from "./plan_form"
  import workflow(PLANS = examplePlans, TEXTS = Set("approved"), SETUPS = List(), DROP = "fix-step-order", FOCUS = Set(),
    REDUCE = true, REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1,
    STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as fsc from "./workflow"
  import fault_basis(POLICY = "approved", FAULT = "fix-only-push", REDUCED = false, CI_FAILURES = 1) as fp from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "fix-only-push", REDUCED = true, CI_FAILURES = 1) as fpr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "return-destination", REDUCED = false, CI_FAILURES = 1) as rd from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "return-destination", REDUCED = true, CI_FAILURES = 1) as rdr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "group-reported", REDUCED = false, CI_FAILURES = 1) as gr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "group-reported", REDUCED = true, CI_FAILURES = 1) as grr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "default-common-head", REDUCED = false, CI_FAILURES = 1) as dh from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "default-common-head", REDUCED = true, CI_FAILURES = 1) as dhr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "preserve-done", REDUCED = false, CI_FAILURES = 1) as pd from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "preserve-done", REDUCED = true, CI_FAILURES = 1) as pdr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "take-offer", REDUCED = false, CI_FAILURES = 1) as tk from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "take-offer", REDUCED = true, CI_FAILURES = 1) as tkr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "all-attesters", REDUCED = false, CI_FAILURES = 1) as aa from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "all-attesters", REDUCED = true, CI_FAILURES = 1) as aar from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "no-open-fix", REDUCED = false, CI_FAILURES = 1) as nf from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "no-open-fix", REDUCED = true, CI_FAILURES = 1) as nfr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "current-ci", REDUCED = false, CI_FAILURES = 1) as cc from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "current-ci", REDUCED = true, CI_FAILURES = 1) as ccr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "separate-merge", REDUCED = false, CI_FAILURES = 1) as sm from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "separate-merge", REDUCED = true, CI_FAILURES = 1) as smr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "merge-needs", REDUCED = false, CI_FAILURES = 1) as mn from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "merge-needs", REDUCED = true, CI_FAILURES = 1) as mnr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "merge-retro", REDUCED = false, CI_FAILURES = 1) as mr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "merge-retro", REDUCED = true, CI_FAILURES = 1) as mrr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "parts-done", REDUCED = false, CI_FAILURES = 1) as pds from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "parts-done", REDUCED = true, CI_FAILURES = 1) as pdsr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "fix-eligible", REDUCED = false, CI_FAILURES = 1) as fe from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "fix-eligible", REDUCED = true, CI_FAILURES = 1) as fer from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "fix-once", REDUCED = false, CI_FAILURES = 2) as fo from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "fix-once", REDUCED = true, CI_FAILURES = 2) as fonr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "fix-drained", REDUCED = false, CI_FAILURES = 1) as fd from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "fix-drained", REDUCED = true, CI_FAILURES = 1) as fdr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "restart-stopped", REDUCED = false, CI_FAILURES = 1) as rs from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "restart-stopped", REDUCED = true, CI_FAILURES = 1) as rsr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "close-done", REDUCED = false, CI_FAILURES = 1) as cd from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "close-done", REDUCED = true, CI_FAILURES = 1) as cdr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "close-no-defect", REDUCED = false, CI_FAILURES = 1) as cnd from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "close-no-defect", REDUCED = true, CI_FAILURES = 1) as cndr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "v-confirm-stale", REDUCED = false, CI_FAILURES = 1) as vc from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "v-confirm-stale", REDUCED = true, CI_FAILURES = 1) as vcr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "v-substitute", REDUCED = false, CI_FAILURES = 1) as vs from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "v-substitute", REDUCED = true, CI_FAILURES = 1) as vsr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "v-late-defect", REDUCED = false, CI_FAILURES = 1) as vl from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "v-late-defect", REDUCED = true, CI_FAILURES = 1) as vlr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "v-serialize-joined", REDUCED = false, CI_FAILURES = 1) as vj from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "v-serialize-joined", REDUCED = true, CI_FAILURES = 1) as vjr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "v-notify-head", REDUCED = false, CI_FAILURES = 1) as vn from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "v-notify-head", REDUCED = true, CI_FAILURES = 1) as vnr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "v-adopt-head", REDUCED = false, CI_FAILURES = 1) as va from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "v-adopt-head", REDUCED = true, CI_FAILURES = 1) as vahr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "v-targets-done", REDUCED = false, CI_FAILURES = 1) as vt from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "v-targets-done", REDUCED = true, CI_FAILURES = 1) as vtr from "./faults"
  // v2-retro-once needs GitHub's refusal of a merge, but fault_basis sets MERGE_REFUSALS = 0.
  // These workflow.qnt instances use that adapter's other bounds, unreduced and reduced.
  import plan_form.REDUCE_ALL from "./plan_form"
  import workflow(PLANS = examplePlans, TEXTS = Set("approved"), SETUPS = List(), DROP = "v2-retro-once", FOCUS = Set(),
    REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1,
    VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as vo from "./workflow"
  import workflow(PLANS = examplePlans, TEXTS = Set("approved"), SETUPS = List(), DROP = "v2-retro-once", FOCUS = Set(),
    REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1,
    VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as vor from "./workflow"
  // v3-return-together runs plan p6031 (examples.qnt, `returnsTogether`), which is no plan of examplePlans that
  // fault_basis binds: workflow.qnt bound as fault_basis binds it, on that plan, unreduced and reduced.
  import workflow(PLANS = [returnsTogether], TEXTS = Set("approved"), SETUPS = List(), DROP = "v3-return-together",
    FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 0,
    STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as vrt from "./workflow"
  import workflow(PLANS = [returnsTogether], TEXTS = Set("approved"), SETUPS = List(), DROP = "v3-return-together",
    FOCUS = Set(), REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 0,
    STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as vrtr from "./workflow"
  // Additional v3-return-together regressions on replay-forward (p7056). The catalog's primary fixture remains
  // returns-together (p6031), and these check the same underlying onlyAllowedStarts property.
  import workflow(PLANS = [replayForward], TEXTS = Set("approved"), SETUPS = [], DROP = "v3-return-together",
    FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as v3rf from "./workflow"
  // As with vrt/vrtr, the `all` reduction acquires each ready step before another report. CI_FAILS=1 avoids R1's
  // nondeterministic CI pass when a task reaches Last; no CI failure occurs in the test.
  import workflow(PLANS = [replayForward], TEXTS = Set("approved"), SETUPS = [], DROP = "v3-return-together",
    FOCUS = Set(), REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as v3rfr from "./workflow"
  // v4-return-ends-replay runs plan p6031 too: workflow.qnt bound as fault_basis binds it, on that plan, unreduced,
  // and reduced under the scope `chains+uncoded`, the deeper run's, in which TLC found the break (finding 9). Under
  // `all`, where `acquire` runs to quiescence, the replayed tester starts as soon as its replay opens, before task 0's
  // failure can return task 1, so these acts are not open to that scope.
  import workflow(PLANS = [returnsTogether], TEXTS = Set("approved"), SETUPS = List(), DROP = "v4-return-ends-replay",
    FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 0,
    STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as vre from "./workflow"
  import workflow(PLANS = [returnsTogether], TEXTS = Set("approved"), SETUPS = List(), DROP = "v4-return-ends-replay",
    FOCUS = Set(), REDUCE = true, REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 1, CLEANUPS = 1,
    MERGE_REFUSALS = 0, STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as vrec from "./workflow"
  // refuse-needs-part runs plan needs-added-part (examples.qnt, `needsAddedPart`), which is no plan of examplePlans:
  // workflow.qnt bound as fault_basis binds it, on that plan, unreduced and reduced.
  import workflow(PLANS = [needsAddedPart], TEXTS = Set("approved"), SETUPS = List(), DROP = "refuse-needs-part",
    FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 0,
    STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as rp from "./workflow"
  import workflow(PLANS = [needsAddedPart], TEXTS = Set("approved"), SETUPS = List(), DROP = "refuse-needs-part",
    FOCUS = Set(), REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 0,
    STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as rpr from "./workflow"
  // fail-records-verdicts: case 1 of the comparison of root spec version 40 with the model's variant4, on plan
  // multitarget, with fault_basis's bounds but no refused merge: GitHub's refusal of task 2's merge, which the merger
  // starts once task 2's last step passed (merger-at-attested), would stop task 2 with its owner told.
  import workflow(PLANS = examplePlans, TEXTS = Set("approved"), SETUPS = List(), DROP = "fail-records-verdicts",
    FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 0,
    STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as frv from "./workflow"
  import workflow(PLANS = examplePlans, TEXTS = Set("approved"), SETUPS = List(), DROP = "fail-records-verdicts",
    FOCUS = Set(), REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 0,
    STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as frvr from "./workflow"
  // return-shares-rework: case 2 of that comparison, on plan p6031 with one CI failure for each task and every other
  // count 0.
  import workflow(PLANS = [returnsTogether], TEXTS = Set("approved"), SETUPS = List(), DROP = "return-shares-rework",
    FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as rsw from "./workflow"
  import workflow(PLANS = [returnsTogether], TEXTS = Set("approved"), SETUPS = List(), DROP = "return-shares-rework",
    FOCUS = Set(), REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as rswr from "./workflow"
  import fault_basis(POLICY = "approved", FAULT = "refuse-steps-and-owner", REDUCED = false, CI_FAILURES = 1) as ro from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-steps-and-owner", REDUCED = true, CI_FAILURES = 1) as ror from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-unattested", REDUCED = false, CI_FAILURES = 1) as ru from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-unattested", REDUCED = true, CI_FAILURES = 1) as rur from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-wait-cycle", REDUCED = false, CI_FAILURES = 1) as rw from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-wait-cycle", REDUCED = true, CI_FAILURES = 1) as rwr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "action-subReport", REDUCED = false, CI_FAILURES = 1) as asr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "action-subReport", REDUCED = true, CI_FAILURES = 1) as asrr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "action-restart", REDUCED = false, CI_FAILURES = 1) as ar from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "action-restart", REDUCED = true, CI_FAILURES = 1) as arr from "./faults"
  pure val VERSION_CYCLE = FIXTURES.select(r => r.name == "version-cycle")[0]
  import workflow(PLANS = [], TEXTS = Set("approved"), SETUPS = [VERSION_CYCLE.with("reduce", false)],
    DROP = "version-wait-cycle", FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0,
    CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as vwc from "./workflow"
  import workflow(PLANS = [], TEXTS = Set("approved"), SETUPS = [VERSION_CYCLE],
    DROP = "version-wait-cycle", FOCUS = Set(), REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0,
    CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as vwcr from "./workflow"
  pure val VERSION_ADD_CYCLE = FIXTURES.select(r => r.name == "version-add-cycle")[0]
  pure val VERSION_EDITABLE = FIXTURES.select(r => r.name == "version-editable")[0]
  pure val VERSION_OWNER = FIXTURES.select(r => r.name == "version-owner")[0]
  pure val VERSION_REFERENCE = FIXTURES.select(r => r.name == "version-reference")[0]
  import workflow(PLANS = [], TEXTS = Set("approved"), SETUPS = [VERSION_ADD_CYCLE.with("reduce", false)],
    DROP = "version-add-wait-cycle", FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0,
    CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as vac from "./workflow"
  import workflow(PLANS = [], TEXTS = Set("approved"), SETUPS = [VERSION_ADD_CYCLE],
    DROP = "version-add-wait-cycle", FOCUS = Set(), REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0,
    CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as vacr from "./workflow"
  import workflow(PLANS = [], TEXTS = Set("approved"), SETUPS = [VERSION_EDITABLE.with("reduce", false)],
    DROP = "version-task-editable", FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0,
    CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as ved from "./workflow"
  import workflow(PLANS = [], TEXTS = Set("approved"), SETUPS = [VERSION_EDITABLE],
    DROP = "version-task-editable", FOCUS = Set(), REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0,
    CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as vedr from "./workflow"
  import workflow(PLANS = [], TEXTS = Set("approved"), SETUPS = [VERSION_OWNER.with("reduce", false)],
    DROP = "version-task-owner", FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0,
    CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as von from "./workflow"
  import workflow(PLANS = [], TEXTS = Set("approved"), SETUPS = [VERSION_OWNER],
    DROP = "version-task-owner", FOCUS = Set(), REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0,
    CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as vonr from "./workflow"
  import workflow(PLANS = [], TEXTS = Set("approved"), SETUPS = [VERSION_REFERENCE.with("reduce", false)],
    DROP = "version-references", FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0,
    CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as vrf from "./workflow"
  import workflow(PLANS = [], TEXTS = Set("approved"), SETUPS = [VERSION_REFERENCE],
    DROP = "version-references", FOCUS = Set(), REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 0, CI_FAILS = 0,
    CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = true) as vrfr from "./workflow"
  action addedVersionCiPassed(t) = if (vacr::state.ci.get(t) == "pass")
    all { vacr::state' = vacr::state, vacr::viol' = vacr::viol } else vacr::ciReport(t, "pass")
  // As in deep_fault: accept either CI choice of reduction R1, without inserting a workflow act.
  action versionCiPassed(t) = if (vwcr::state.ci.get(t) == "pass")
    all { vwcr::state' = vwcr::state, vwcr::viol' = vwcr::viol } else vwcr::ciReport(t, "pass")

  // Keep the membership-checked continuations shallow enough for the Rust evaluator's JSON reader.
  action startNeedsPartChild = rp::endMerger(0)
    .expect(rp::enabledWork(rp::state).contains(("nextChange", rp::arg(-2))))
    .then(rp::nextChange(-2))
    .expect(rp::mergeIssue(rp::state, 4) == -2 and
      rp::enabledWork(rp::state).contains(("startTask", rp::arg(4))))
    .then(rp::startTask(4))
    .expect(rp::enabledWork(rp::state).contains(("acquire", rp::arg(5)))).then(rp::acquire(5))
    .expect(rp::enabledWork(rp::state).contains(("pass", rp::arg(5)))).then(rp::pass(5, false))
    .expect(rp::enabledWork(rp::state).contains(("settle", rp::arg(4)))).then(rp::settle(4))
    .expect(rp::enabledWork(rp::state).contains(("acquire", rp::arg(6)))).then(rp::acquire(6))
    .expect(rp::enabledWork(rp::state).contains(("pass", rp::arg(6).with("push", true)))).then(rp::pass(6, true))
    .expect(rp::enabledWork(rp::state).contains(("settle", rp::arg(4)))).then(rp::settle(4))
    .expect(rp::enabledWork(rp::state).contains(("acquire", rp::arg(7))))
  action finishNeedsPartChild = rp::acquire(7)
    .expect(rp::enabledWork(rp::state).contains(("acquire", rp::arg(8)))).then(rp::acquire(8))
    .expect(rp::enabledWork(rp::state).contains(("pass", rp::arg(7)))).then(rp::pass(7, false))
    .expect(rp::enabledWork(rp::state).contains(("pass", rp::arg(8)))).then(rp::pass(8, false))
    .expect(rp::enabledWork(rp::state).contains(("settle", rp::arg(4)))).then(rp::settle(4))
    .expect(rp::enabledWork(rp::state).contains(("tellAttested", rp::arg(4)))).then(rp::tellAttested(4))
    .expect(rp::enabledWork(rp::state).contains(("acquire", rp::arg(9)))).then(rp::acquire(9))
    .expect(rp::enabledWork(rp::state).contains(("pass", rp::arg(9)))).then(rp::pass(9, false))
    .expect(rp::enabledWork(rp::state).contains(("settle", rp::arg(4)))).then(rp::settle(4))
    .expect(rp::enabledWork(rp::state).contains(("lastDone", rp::arg(4)))).then(rp::lastDone(4))
    .then(if (rp::state.ci.get(4) == "pass") all { rp::state' = rp::state, rp::viol' = rp::viol } else all {
      rp::enabledWork(rp::state).contains(("ciReport", rp::arg(4).with("res", "pass"))),
      rp::ciReport(4, "pass")
    })
    .expect(rp::enabledWork(rp::state).contains(("merge", rp::arg(4)))).then(rp::merge(4))
    .expect(rp::enabledWork(rp::state).contains(("close", rp::arg(-2)))).then(rp::close(-2))
  action startNeedsPartChildReduced = rpr::endMerger(0)
    .expect(rpr::enabledWork(rpr::state).contains(("nextChange", rpr::arg(-2))))
    .then(rpr::nextChange(-2))
    .expect(rpr::mergeIssue(rpr::state, 4) == -2 and
      rpr::enabledWork(rpr::state).contains(("startTask", rpr::arg(4))))
    .then(rpr::startTask(4))
    .expect(rpr::enabledWork(rpr::state).contains(("acquire", rpr::arg(5)))).then(rpr::acquire(5))
    .expect(rpr::enabledWork(rpr::state).contains(("pass", rpr::arg(5)))).then(rpr::pass(5, false))
    .expect(rpr::enabledWork(rpr::state).contains(("settle", rpr::arg(4)))).then(rpr::settle(4))
    .expect(rpr::enabledWork(rpr::state).contains(("acquire", rpr::arg(6)))).then(rpr::acquire(6))
    .expect(rpr::enabledWork(rpr::state).contains(("pass", rpr::arg(6).with("push", true)))).then(rpr::pass(6, true))
    .expect(rpr::enabledWork(rpr::state).contains(("settle", rpr::arg(4)))).then(rpr::settle(4))
    .expect(rpr::enabledWork(rpr::state).contains(("acquire", rpr::arg(7))))
  action finishNeedsPartChildReduced = rpr::acquire(7)
    .expect(rpr::enabledWork(rpr::state).contains(("acquire", rpr::arg(8)))).then(rpr::acquire(8))
    .expect(rpr::enabledWork(rpr::state).contains(("pass", rpr::arg(7)))).then(rpr::pass(7, false))
    .expect(rpr::enabledWork(rpr::state).contains(("pass", rpr::arg(8)))).then(rpr::pass(8, false))
    .expect(rpr::enabledWork(rpr::state).contains(("settle", rpr::arg(4)))).then(rpr::settle(4))
    .expect(rpr::enabledWork(rpr::state).contains(("tellAttested", rpr::arg(4)))).then(rpr::tellAttested(4))
    .expect(rpr::enabledWork(rpr::state).contains(("acquire", rpr::arg(9)))).then(rpr::acquire(9))
    .expect(rpr::enabledWork(rpr::state).contains(("pass", rpr::arg(9)))).then(rpr::pass(9, false))
    .expect(rpr::enabledWork(rpr::state).contains(("settle", rpr::arg(4)))).then(rpr::settle(4))
    .expect(rpr::enabledWork(rpr::state).contains(("lastDone", rpr::arg(4)))).then(rpr::lastDone(4))
    .then(if (rpr::state.ci.get(4) == "pass") all { rpr::state' = rpr::state, rpr::viol' = rpr::viol } else all {
      rpr::enabledWork(rpr::state).contains(("ciReport", rpr::arg(4).with("res", "pass"))),
      rpr::ciReport(4, "pass")
    })
    .expect(rpr::enabledWork(rpr::state).contains(("merge", rpr::arg(4)))).then(rpr::merge(4))
    .expect(rpr::enabledWork(rpr::state).contains(("close", rpr::arg(-2)))).then(rpr::close(-2))

  run startNeedsTest = sn::initPlan(earlyPlan).then(sn::startTask(1)).expect(sn::viol.contains("startOrder"))
  run startNeedsReducedTest = snr::initPlan(earlyPlan).then(snr::startTask(1)).expect(snr::viol.contains("startOrder"))

  run partParentTest = pp::initPlan(nested).then(pp::startTask(1)).expect(pp::viol.contains("startOrder"))
  run partParentReducedTest = ppr::initPlan(nested).then(ppr::startTask(1)).expect(ppr::viol.contains("startOrder"))

  run partAddedTest = pa::initPlan(nestedRepair).then(pa::startTask(0)).then(pa::startTask(3))
    .expect(pa::viol.contains("startOrder"))
  run partAddedReducedTest = par::initPlan(nestedRepair).then(par::startTask(0)).then(par::startTask(3))
    .expect(par::viol.contains("startOrder"))

  run agentFreeTest = af::initPlan(shared).then(af::startTask(0)).then(af::startTask(1))
    .then(af::acquire(0)).then(af::acquire(1)).expect(af::viol.contains("oneStepPerAgent"))
  run agentFreeReducedTest = afr::initPlan(shared).then(afr::startTask(0)).then(afr::startTask(1))
    .then(afr::acquire(0)).then(afr::acquire(1)).expect(afr::viol.contains("oneStepPerAgent"))

  // The second implementation step is ready, and its agent free, while the first one's fix runs.
  run fixStepOrderTest = fs::initPlan(laterImplementation).then(fs::startTask(0)).then(fs::acquire(0))
    .then(fs::pass(0, true)).then(fs::settle(0)).then(fs::acquire(1)).then(fs::ciReport(0, "fail"))
    .then(fs::startFix(0)).then(fs::runFix(0)).then(fs::pass(1, false)).then(fs::settle(0))
    .then(fs::acquire(2)).expect(fs::viol.contains("onlyAllowedStarts"))
  run fixStepOrderReducedTest = fsr::initPlan(laterImplementation).then(fsr::startTask(0)).then(fsr::acquire(0))
    .then(fsr::pass(0, true)).then(fsr::settle(0)).then(fsr::acquire(1)).then(fsr::ciReport(0, "fail"))
    .then(fsr::startFix(0)).then(fsr::runFix(0)).then(fsr::pass(1, false)).then(fsr::settle(0))
    .then(fsr::acquire(2)).expect(fsr::viol.contains("onlyAllowedStarts"))
  // The same acts under `chains+uncoded`, where another actor's act may come before an `acquire`:
  // `step` offers the start of the second implementation step, since no other move of Legion is enabled.
  run fixStepOrderChainsTest = fsc::initPlan(laterImplementation).then(fsc::startTask(0)).then(fsc::acquire(0))
    .then(fsc::pass(0, true)).then(fsc::settle(0)).then(fsc::acquire(1)).then(fsc::ciReport(0, "fail"))
    .then(fsc::startFix(0)).then(fsc::runFix(0)).then(fsc::pass(1, false)).then(fsc::settle(0))
    .expect(fsc::enabledWork(fsc::state).contains(("acquire", fsc::arg(2))))
    .then(fsc::acquire(2)).expect(fsc::viol.contains("onlyAllowedStarts"))

  run fixOnlyPushTest = fp::initPlan(independent).then(fp::startTask(0)).then(fp::acquire(0))
    .then(fp::pass(0, true)).then(fp::settle(0)).then(fp::acquire(1)).then(fp::ciReport(0, "fail"))
    .then(fp::startFix(0)).then(fp::runFix(0)).then(fp::pass(1, true)).expect(fp::viol.contains("fixAlone"))
  run fixOnlyPushReducedTest = fpr::initPlan(independent).then(fpr::startTask(0)).then(fpr::acquire(0))
    .then(fpr::pass(0, true)).then(fpr::settle(0)).then(fpr::acquire(1)).then(fpr::ciReport(0, "fail"))
    .then(fpr::startFix(0)).then(fpr::runFix(0)).then(fpr::pass(1, true)).expect(fpr::viol.contains("fixAlone"))

  run returnDestinationTest = rd::initPlan(defaultPlan).then(rd::startTask(0)).then(rd::acquire(0))
    .then(rd::reportFailure(0, Set(), 3)).then(rd::settle(0)).expect(rd::viol.contains("onlyAllowedStarts"))
  run returnDestinationReducedTest = rdr::initPlan(defaultPlan).then(rdr::startTask(0)).then(rdr::acquire(0))
    .then(rdr::reportFailure(0, Set(), 3)).then(rdr::settle(0)).expect(rdr::viol.contains("onlyAllowedStarts"))

  run groupReportedTest = gr::initPlan(defaultPlan).then(gr::startTask(0)).then(gr::settle(0))
    .expect(gr::viol.contains("onlyAllowedStarts"))
  run groupReportedReducedTest = grr::initPlan(defaultPlan).then(grr::startTask(0)).then(grr::settle(0))
    .expect(grr::viol.contains("onlyAllowedStarts"))

  run defaultCommonHeadTest = dh::initPlan(defaultPlan).then(dh::startTask(0)).then(dh::acquire(0))
    .then(dh::pass(0, false)).then(dh::settle(0)).then(dh::acquire(1)).then(dh::pass(1, true))
    .then(dh::settle(0)).then(dh::acquire(2)).then(dh::acquire(3)).then(dh::pass(2, true)).then(dh::pass(3, false))
    .then(dh::settle(0)).expect(dh::viol.contains("onlyAllowedStarts"))
  run defaultCommonHeadReducedTest = dhr::initPlan(defaultPlan).then(dhr::startTask(0)).then(dhr::acquire(0))
    .then(dhr::pass(0, false)).then(dhr::settle(0)).then(dhr::acquire(1)).then(dhr::pass(1, true))
    .then(dhr::settle(0)).then(dhr::acquire(2)).then(dhr::acquire(3)).then(dhr::pass(2, true)).then(dhr::pass(3, false))
    .then(dhr::settle(0)).expect(dhr::viol.contains("onlyAllowedStarts"))

  // Task 0 merges while task 1 runs, which keeps the issue open; the owner then stops task 0. Task 0's last step
  // starts its merger at once (merger-at-attested).
  run preserveDoneTest = pd::initPlan(shared).then(pd::startTask(0)).then(pd::startTask(1)).then(pd::acquire(0))
    .then(pd::pass(0, false)).then(pd::settle(0)).then(pd::acquire(1)).then(pd::lastDone(0))
    .then(pd::ciReport(0, "pass")).then(pd::merge(0)).then(pd::stop(0)).expect(pd::viol.contains("doneStays"))
  run preserveDoneReducedTest = pdr::initPlan(shared).then(pdr::startTask(0)).then(pdr::startTask(1)).then(pdr::acquire(0))
    .then(pdr::pass(0, false)).then(pdr::settle(0)).then(pdr::acquire(1)).then(pdr::lastDone(0))
    .then(pdr::ciReport(0, "pass")).then(pdr::merge(0)).then(pdr::stop(0)).expect(pdr::viol.contains("doneStays"))

  // Task 0's implementer takes a head that Legion never told it: nothing changes, so the step does not
  // make the measure smaller, and the agent can take it again without end.
  run takeOfferTest = tk::initPlan(earlyPlan).then(tk::startTask(0)).then(tk::acquire(0)).then(tk::takeHead(0))
    .expect(tk::viol.contains("measure"))
  run takeOfferReducedTest = tkr::initPlan(earlyPlan).then(tkr::startTask(0)).then(tkr::acquire(0))
    .then(tkr::takeHead(0)).expect(tkr::viol.contains("measure"))

  run allAttestersTest = aa::initPlan(afterAttester).then(aa::startTask(0)).then(aa::acquire(0))
    .then(aa::pass(0, true)).then(aa::settle(0)).then(aa::startTask(1)).then(aa::acquire(1))
    .then(aa::ciReport(0, "pass")).then(aa::lastDone(0)).expect(aa::viol.contains("attestedDone"))
  run allAttestersReducedTest = aar::initPlan(afterAttester).then(aar::startTask(0)).then(aar::acquire(0))
    .then(aar::pass(0, true)).then(aar::settle(0)).then(aar::startTask(1)).then(aar::acquire(1))
    .then(aar::ciReport(0, "pass")).then(aar::lastDone(0)).expect(aar::viol.contains("attestedDone"))

  // Task 0's fix waits while its implementer implements task 1; task 0's merger starts and it merges meanwhile.
  run noOpenFixTest = nf::initPlan(sharedImplementer).then(nf::startTask(0)).then(nf::startTask(1))
    .then(nf::acquire(0)).then(nf::pass(0, true)).then(nf::settle(0)).then(nf::acquire(1)).then(nf::acquire(2))
    .then(nf::ciReport(0, "fail")).then(nf::startFix(0)).then(nf::pass(1, true)).then(nf::settle(0))
    .then(nf::lastDone(0)).then(nf::tellAttested(0)).then(nf::ciReport(0, "pass")).then(nf::merge(0)).then(nf::pass(2, true))
    .then(nf::runFix(0)).then(nf::settle(1)).then(nf::acquire(3)).then(nf::endFix(0, true)).then(nf::afterFix(0))
    .expect(nf::viol.contains("doneStays"))
  run noOpenFixReducedTest = nfr::initPlan(sharedImplementer).then(nfr::startTask(0)).then(nfr::startTask(1))
    .then(nfr::acquire(0)).then(nfr::pass(0, true)).then(nfr::settle(0)).then(nfr::acquire(1)).then(nfr::acquire(2))
    .then(nfr::ciReport(0, "fail")).then(nfr::startFix(0)).then(nfr::pass(1, true)).then(nfr::settle(0))
    .then(nfr::lastDone(0)).then(nfr::tellAttested(0)).then(nfr::ciReport(0, "pass")).then(nfr::merge(0)).then(nfr::pass(2, true))
    .then(nfr::runFix(0)).then(nfr::settle(1)).then(nfr::acquire(3)).then(nfr::endFix(0, true)).then(nfr::afterFix(0))
    .expect(nfr::viol.contains("doneStays"))

  // With current-ci dropped, task 0 merges with no CI result. The defect after its merge starts the next change,
  // whose default steps (task 1, steps 1 to 5) run and merge; then the issue waits for task 0's CI pass, which no act
  // can bring.
  run currentCiTest = cc::initPlan(stopped).then(cc::startTask(0)).then(cc::acquire(0)).then(cc::stop(0))
    .then(cc::restart(0)).then(cc::startTask(0)).then(cc::acquire(0)).then(cc::pass(0, false)).then(cc::settle(0))
    .then(cc::lastDone(0)).then(cc::reportDefect(0)).then(cc::merge(0)).then(cc::endMerger(0)).then(cc::nextChange)
    .then(cc::runDefaultChange(1, 1)).expect(not(cc::completion))
  run currentCiReducedTest = ccr::initPlan(stopped).then(ccr::startTask(0)).then(ccr::acquire(0)).then(ccr::stop(0))
    .then(ccr::restart(0)).then(ccr::startTask(0)).then(ccr::acquire(0)).then(ccr::pass(0, false)).then(ccr::settle(0))
    .then(ccr::lastDone(0)).then(ccr::reportDefect(0)).then(ccr::merge(0)).then(ccr::endMerger(0)).then(ccr::nextChange)
    .then(ccr::runDefaultChange(1, 1)).expect(not(ccr::completion))

  // Task 1's tester passes task 0 and Legion tells task 0's new attested head; task 0 merges though it does not merge
  // by itself. Task 1's last step starts its merger (merger-at-attested), and with the rule dropped so does task 0's.
  run separateMergeTest = sm::initPlan(earlyChain).then(sm::startTask(0)).then(sm::acquire(0)).then(sm::pass(0, true))
    .then(sm::settle(0)).then(sm::startTask(1)).then(sm::startTask(2)).then(sm::acquire(1)).then(sm::acquire(2))
    .then(sm::pass(1, false)).then(sm::settle(1)).then(sm::tellAttested(0)).then(sm::lastDone(1))
    .then(sm::lastDone(0)).then(sm::ciReport(0, "pass")).then(sm::merge(0)).expect(sm::viol.contains("mergeOrder"))
  run separateMergeReducedTest = smr::initPlan(earlyChain).then(smr::startTask(0)).then(smr::acquire(0)).then(smr::pass(0, true))
    .then(smr::settle(0)).then(smr::startTask(1)).then(smr::startTask(2)).then(smr::acquire(1)).then(smr::acquire(2))
    .then(smr::pass(1, false)).then(smr::settle(1)).then(smr::tellAttested(0)).then(smr::lastDone(1))
    .then(smr::lastDone(0)).then(smr::ciReport(0, "pass")).then(smr::merge(0)).expect(smr::viol.contains("mergeOrder"))

  // Task 2, which needs task 0 and attests nothing, merges while task 0 is not done. Task 0's tester, task 1, cannot:
  // it finishes only after task 0 is done (v-targets-done). Task 1's tester passes task 0 first, so that task 2's
  // input is attested at a head that task 2 holds (v-adopt-head). The last steps of tasks 1 and 2 start their mergers
  // (merger-at-attested).
  run mergeNeedsTest = mn::initPlan(earlyPlan).then(mn::startTask(0)).then(mn::acquire(0)).then(mn::pass(0, true))
    .then(mn::settle(0)).then(mn::startTask(1)).then(mn::startTask(2)).then(mn::acquire(1)).then(mn::acquire(2))
    .then(mn::pass(1, false)).then(mn::settle(1)).then(mn::tellAttested(0)).then(mn::lastDone(1))
    .then(mn::pass(2, false)).then(mn::settle(2)).then(mn::lastDone(2)).then(mn::ciReport(2, "pass"))
    .then(mn::merge(2)).expect(mn::viol.contains("mergeOrder"))
  run mergeNeedsReducedTest = mnr::initPlan(earlyPlan).then(mnr::startTask(0)).then(mnr::acquire(0)).then(mnr::pass(0, true))
    .then(mnr::settle(0)).then(mnr::startTask(1)).then(mnr::startTask(2)).then(mnr::acquire(1)).then(mnr::acquire(2))
    .then(mnr::pass(1, false)).then(mnr::settle(1)).then(mnr::tellAttested(0)).then(mnr::lastDone(1))
    .then(mnr::pass(2, false)).then(mnr::settle(2)).then(mnr::lastDone(2)).then(mnr::ciReport(2, "pass"))
    .then(mnr::merge(2)).expect(mnr::viol.contains("mergeOrder"))

  run mergeRetroTest = mr::initPlan(stopped).then(mr::startTask(0)).then(mr::acquire(0)).then(mr::pass(0, false))
    .then(mr::settle(0)).then(mr::lastDone(0)).then(mr::ciReport(0, "pass")).then(mr::merge(0))
    .expect(mr::viol.contains("oneRetroPerMerge"))
  run mergeRetroReducedTest = mrr::initPlan(stopped).then(mrr::startTask(0)).then(mrr::acquire(0)).then(mrr::pass(0, false))
    .then(mrr::settle(0)).then(mrr::lastDone(0)).then(mrr::ciReport(0, "pass")).then(mrr::merge(0))
    .expect(mrr::viol.contains("oneRetroPerMerge"))

  run partsDoneTest = pds::initPlan(nested).then(pds::startTask(0)).then(pds::startTask(1)).then(pds::acquire(0))
    .then(pds::stop(0)).then(pds::restart(0)).then(pds::startTask(0)).then(pds::startTask(1)).then(pds::acquire(0))
    .then(pds::subReport(0)).then(pds::lastDone(0)).then(pds::ciReport(0, "pass")).then(pds::reportDefect(0))
    .then(pds::merge(0)).then(pds::pass(0, true)).then(pds::settle(1)).then(pds::acquire(1)).then(pds::pass(1, false))
    .then(pds::settle(1)).then(pds::tellAttested(1)).then(pds::ciReport(1, "pass")).then(pds::lastDone(1))
    .expect(not(pds::completion))
  run partsDoneReducedTest = pdsr::initPlan(nested).then(pdsr::startTask(0)).then(pdsr::startTask(1)).then(pdsr::acquire(0))
    .then(pdsr::stop(0)).then(pdsr::restart(0)).then(pdsr::startTask(0)).then(pdsr::startTask(1)).then(pdsr::acquire(0))
    .then(pdsr::subReport(0)).then(pdsr::lastDone(0)).then(pdsr::ciReport(0, "pass")).then(pdsr::reportDefect(0))
    .then(pdsr::merge(0)).then(pdsr::pass(0, true)).then(pdsr::settle(1)).then(pdsr::acquire(1)).then(pdsr::pass(1, false))
    .then(pdsr::settle(1)).then(pdsr::tellAttested(1)).then(pdsr::ciReport(1, "pass")).then(pdsr::lastDone(1))
    .expect(not(pdsr::completion))

  run fixEligibleTest = fe::initPlan(independent).then(fe::startTask(0)).then(fe::acquire(0))
    .then(fe::ciReport(0, "fail")).then(fe::startFix(0)).expect(fe::viol.contains("onlyAllowedStarts"))
  run fixEligibleReducedTest = fer::initPlan(independent).then(fer::startTask(0)).then(fer::acquire(0))
    .then(fer::ciReport(0, "fail")).then(fer::startFix(0)).expect(fer::viol.contains("onlyAllowedStarts"))

  // A fix with no commit, then a second failed result at the same head; Legion tells the head that the review
  // attested once the fix ended. Unreduced, CI fails before task 0's last step starts its merger.
  run fixOnceTest = fo::initPlan(independent).then(fo::startTask(0)).then(fo::acquire(0)).then(fo::pass(0, true))
    .then(fo::settle(0)).then(fo::acquire(1)).then(fo::ciReport(0, "fail")).then(fo::startFix(0)).then(fo::runFix(0))
    .then(fo::endFix(0, false)).then(fo::pass(1, false)).then(fo::afterFix(0)).then(fo::settle(0))
    .then(fo::tellAttested(0)).then(fo::ciReport(0, "fail")).then(fo::startFix(0))
    .expect(fo::viol.contains("oneFixPerHead"))
  // Reduced, the last step of a task that merges by itself starts its merger before CI reports (merger-at-attested),
  // and no fix starts at the merge: on plan early, task 0, which tasks 1 and 2 need, waits at its last step for a fix
  // with no commit, and CI fails again at the same head.
  run fixOnceReducedTest = fonr::initPlan(earlyPlan).then(fonr::startTask(0)).then(fonr::acquire(0))
    .then(fonr::pass(0, true)).then(fonr::settle(0)).then(fonr::startTask(1)).then(fonr::startTask(2))
    .then(fonr::acquire(1)).then(fonr::acquire(2)).then(fonr::ciReport(0, "fail")).then(fonr::startFix(0))
    .then(fonr::runFix(0)).then(fonr::endFix(0, false)).then(fonr::afterFix(0)).then(fonr::ciReport(0, "fail"))
    .then(fonr::startFix(0)).expect(fonr::viol.contains("oneFixPerHead"))

  run fixDrainedTest = fd::initPlan(independent).then(fd::startTask(0)).then(fd::acquire(0))
    .then(fd::pass(0, true)).then(fd::settle(0)).then(fd::acquire(1)).then(fd::ciReport(0, "fail"))
    .then(fd::startFix(0)).then(fd::runFix(0)).then(fd::endFix(0, true)).then(fd::afterFix(0))
    .expect(fd::viol.contains("onlyAllowedStarts"))
  run fixDrainedReducedTest = fdr::initPlan(independent).then(fdr::startTask(0)).then(fdr::acquire(0))
    .then(fdr::pass(0, true)).then(fdr::settle(0)).then(fdr::acquire(1)).then(fdr::ciReport(0, "fail"))
    .then(fdr::startFix(0)).then(fdr::runFix(0)).then(fdr::endFix(0, true)).then(fdr::afterFix(0))
    .expect(fdr::viol.contains("onlyAllowedStarts"))

  // As preserveDoneTest, with a later version that restarts the Done task 0.
  run restartStoppedTest = rs::initPlan(shared).then(rs::startTask(0)).then(rs::startTask(1)).then(rs::acquire(0))
    .then(rs::pass(0, false)).then(rs::settle(0)).then(rs::acquire(1)).then(rs::lastDone(0))
    .then(rs::ciReport(0, "pass")).then(rs::merge(0)).then(rs::restart(0)).expect(rs::viol.contains("doneStays"))
  run restartStoppedReducedTest = rsr::initPlan(shared).then(rsr::startTask(0)).then(rsr::startTask(1)).then(rsr::acquire(0))
    .then(rsr::pass(0, false)).then(rsr::settle(0)).then(rsr::acquire(1)).then(rsr::lastDone(0))
    .then(rsr::ciReport(0, "pass")).then(rsr::merge(0)).then(rsr::restart(0)).expect(rsr::viol.contains("doneStays"))

  run closeDoneTest = cd::initPlan(stopped).then(cd::startTask(0)).then(cd::acquire(0)).then(cd::ciReport(0, "pass"))
    .then(cd::close).expect(cd::viol.contains("closeOnlyWhenDone"))
  run closeDoneReducedTest = cdr::initPlan(stopped).then(cdr::startTask(0)).then(cdr::acquire(0)).then(cdr::ciReport(0, "pass"))
    .then(cdr::close).expect(cdr::viol.contains("closeOnlyWhenDone"))

  run closeNoDefectTest = cnd::initPlan(stopped).then(cnd::startTask(0)).then(cnd::acquire(0))
    .then(cnd::pass(0, false)).then(cnd::settle(0)).then(cnd::lastDone(0)).then(cnd::ciReport(0, "pass"))
    .then(cnd::reportDefect(0)).then(cnd::merge(0)).then(cnd::close).expect(cnd::viol.contains("closeOnlyWhenDone"))
  run closeNoDefectReducedTest = cndr::initPlan(stopped).then(cndr::startTask(0)).then(cndr::acquire(0))
    .then(cndr::pass(0, false)).then(cndr::settle(0)).then(cndr::lastDone(0)).then(cndr::ciReport(0, "pass"))
    .then(cndr::reportDefect(0)).then(cndr::merge(0)).then(cndr::close).expect(cndr::viol.contains("closeOnlyWhenDone"))

  run confirmStaleTest = vc::initPlan(stale).then(vc::startTask(0)).then(vc::acquire(0)).then(vc::stop(0))
    .then(vc::restart(0)).then(vc::startTask(0)).then(vc::acquire(0)).then(vc::pass(0, false)).then(vc::settle(0))
    .then(vc::tellAttested(0)).then(vc::acquire(1)).then(vc::pass(1, true)).then(vc::settle(0))
    .then(vc::ciReport(0, "pass")).expect(not(vc::completion))
  run confirmStaleReducedTest = vcr::initPlan(stale).then(vcr::startTask(0)).then(vcr::acquire(0)).then(vcr::stop(0))
    .then(vcr::restart(0)).then(vcr::startTask(0)).then(vcr::acquire(0)).then(vcr::pass(0, false)).then(vcr::settle(0))
    .then(vcr::tellAttested(0)).then(vcr::acquire(1)).then(vcr::pass(1, true)).then(vcr::settle(0))
    .then(vcr::ciReport(0, "pass")).expect(not(vcr::completion))

  run substituteTest = vs::initPlan(oldinput).then(vs::startTask(0)).then(vs::acquire(0)).then(vs::stop(0))
    .then(vs::restart(0)).then(vs::startTask(0)).then(vs::acquire(0)).then(vs::pass(0, true)).then(vs::settle(0))
    .then(vs::acquire(1)).then(vs::pass(1, false)).then(vs::settle(0)).then(vs::tellAttested(0)).then(vs::startTask(1))
    .then(vs::acquire(2)).then(vs::ciReport(0, "pass")).then(vs::lastDone(0)).then(vs::reportDefect(0))
    .then(vs::pass(2, true)).then(vs::settle(1)).then(vs::acquire(3)).then(vs::reportFailure(3, Set(1), -1))
    .then(vs::settle(1)).then(vs::acquire(2)).then(vs::pass(2, true)).then(vs::settle(1)).then(vs::acquire(3))
    .then(vs::ciReport(1, "pass")).expect(not(vs::completion))
  run substituteReducedTest = vsr::initPlan(oldinput).then(vsr::startTask(0)).then(vsr::acquire(0)).then(vsr::stop(0))
    .then(vsr::restart(0)).then(vsr::startTask(0)).then(vsr::acquire(0)).then(vsr::pass(0, true)).then(vsr::settle(0))
    .then(vsr::acquire(1)).then(vsr::pass(1, false)).then(vsr::settle(0)).then(vsr::tellAttested(0)).then(vsr::startTask(1))
    .then(vsr::acquire(2)).then(vsr::ciReport(0, "pass")).then(vsr::lastDone(0)).then(vsr::reportDefect(0))
    .then(vsr::pass(2, true)).then(vsr::settle(1)).then(vsr::acquire(3)).then(vsr::reportFailure(3, Set(1), -1))
    .then(vsr::settle(1)).then(vsr::acquire(2)).then(vsr::pass(2, true)).then(vsr::settle(1)).then(vsr::acquire(3))
    .then(vsr::ciReport(1, "pass")).expect(not(vsr::completion))

  // Task 2's last step starts its merger at once (merger-at-attested), and the stale pass runs again at its merge.
  run lateDefectTest = vl::initPlan(multitarget).then(vl::startTask(0)).then(vl::startTask(1)).then(vl::acquire(0))
    .then(vl::acquire(1)).then(vl::stop(0)).then(vl::restart(0)).then(vl::startTask(0)).then(vl::acquire(0))
    .then(vl::pass(0, true)).then(vl::settle(0)).then(vl::pass(1, true)).then(vl::settle(1)).then(vl::startTask(2))
    .then(vl::acquire(2)).then(vl::pass(2, false)).then(vl::settle(2)).then(vl::tellAttested(0)).then(vl::tellAttested(1))
    .then(vl::lastDone(2)).then(vl::takeHead(2)).then(vl::ciReport(0, "pass")).then(vl::lastDone(0))
    .then(vl::reportDefect(0)).then(vl::ciReport(1, "fail")).then(vl::startFix(1)).then(vl::runFix(1))
    .then(vl::endFix(1, true)).then(vl::afterFix(1)).then(vl::confirm(2, 0)).then(vl::acquire(2))
    .then(vl::reportFailure(2, Set(0, 1), -1)).then(vl::settle(2)).then(vl::acquire(1)).then(vl::pass(1, true))
    .then(vl::settle(1)).then(vl::rejoin(2)).then(vl::acquire(2)).then(vl::pass(2, false)).then(vl::settle(2))
    .then(vl::tellAttested(1)).then(vl::lastDone(2)).then(vl::takeHead(2)).then(vl::ciReport(1, "pass"))
    .then(vl::lastDone(1)).then(vl::ciReport(2, "pass")).expect(not(vl::completion))
  run lateDefectReducedTest = vlr::initPlan(multitarget).then(vlr::startTask(0)).then(vlr::startTask(1)).then(vlr::acquire(0))
    .then(vlr::acquire(1)).then(vlr::stop(0)).then(vlr::restart(0)).then(vlr::startTask(0)).then(vlr::acquire(0))
    .then(vlr::pass(0, true)).then(vlr::settle(0)).then(vlr::pass(1, true)).then(vlr::settle(1)).then(vlr::startTask(2))
    .then(vlr::acquire(2)).then(vlr::pass(2, false)).then(vlr::settle(2)).then(vlr::tellAttested(0)).then(vlr::tellAttested(1))
    .then(vlr::lastDone(2)).then(vlr::takeHead(2)).then(vlr::ciReport(0, "pass")).then(vlr::lastDone(0))
    .then(vlr::reportDefect(0)).then(vlr::ciReport(1, "fail")).then(vlr::startFix(1)).then(vlr::runFix(1))
    .then(vlr::endFix(1, true)).then(vlr::afterFix(1)).then(vlr::confirm(2, 0)).then(vlr::acquire(2))
    .then(vlr::reportFailure(2, Set(0, 1), -1)).then(vlr::settle(2)).then(vlr::acquire(1)).then(vlr::pass(1, true))
    .then(vlr::settle(1)).then(vlr::rejoin(2)).then(vlr::acquire(2)).then(vlr::pass(2, false)).then(vlr::settle(2))
    .then(vlr::tellAttested(1)).then(vlr::lastDone(2)).then(vlr::takeHead(2)).then(vlr::ciReport(1, "pass"))
    .then(vlr::lastDone(1)).then(vlr::ciReport(2, "pass")).expect(not(vlr::completion))

  run serializeJoinedTest = vj::initPlan(serial).then(vj::startTask(0)).then(vj::acquire(0)).then(vj::acquire(1))
    .expect(vj::viol.contains("oneStepPerAgent"))
  run serializeJoinedReducedTest = vjr::initPlan(serial).then(vjr::startTask(0)).then(vjr::acquire(0)).then(vjr::acquire(1))
    .expect(vjr::viol.contains("oneStepPerAgent"))

  // A's fix pushes after U started; T confirms A at the new head, and with no notice U never takes it. The last steps
  // of T and U start their mergers (merger-at-attested), and U waits at its merge.
  run notifyHeadTest = vn::initPlan(earlyPlan).then(vn::startTask(0)).then(vn::acquire(0)).then(vn::stop(0))
    .then(vn::restart(0)).then(vn::startTask(0)).then(vn::acquire(0)).then(vn::pass(0, true)).then(vn::settle(0))
    .then(vn::startTask(1)).then(vn::startTask(2)).then(vn::acquire(1)).then(vn::acquire(2))
    .then(vn::ciReport(0, "fail")).then(vn::startFix(0)).then(vn::runFix(0)).then(vn::endFix(0, true))
    .then(vn::afterFix(0)).then(vn::pass(1, false)).then(vn::settle(1)).then(vn::confirm(1, 0)).then(vn::acquire(1))
    .then(vn::pass(1, false)).then(vn::settle(1)).then(vn::lastDone(1)).then(vn::pass(2, false)).then(vn::settle(2))
    .then(vn::lastDone(2)).then(vn::ciReport(0, "pass")).then(vn::lastDone(0)).then(vn::ciReport(1, "pass"))
    .then(vn::merge(1)).then(vn::reportDefect(1)).then(vn::ciReport(2, "pass")).expect(not(vn::completion))
  run notifyHeadReducedTest = vnr::initPlan(earlyPlan).then(vnr::startTask(0)).then(vnr::acquire(0)).then(vnr::stop(0))
    .then(vnr::restart(0)).then(vnr::startTask(0)).then(vnr::acquire(0)).then(vnr::pass(0, true)).then(vnr::settle(0))
    .then(vnr::startTask(1)).then(vnr::startTask(2)).then(vnr::acquire(1)).then(vnr::acquire(2))
    .then(vnr::ciReport(0, "fail")).then(vnr::startFix(0)).then(vnr::runFix(0)).then(vnr::endFix(0, true))
    .then(vnr::afterFix(0)).then(vnr::pass(1, false)).then(vnr::settle(1)).then(vnr::confirm(1, 0)).then(vnr::acquire(1))
    .then(vnr::pass(1, false)).then(vnr::settle(1)).then(vnr::lastDone(1)).then(vnr::pass(2, false)).then(vnr::settle(2))
    .then(vnr::lastDone(2)).then(vnr::ciReport(0, "pass")).then(vnr::lastDone(0)).then(vnr::ciReport(1, "pass"))
    .then(vnr::merge(1)).then(vnr::reportDefect(1)).then(vnr::ciReport(2, "pass")).expect(not(vnr::completion))

  run adoptHeadTest = va::initPlan(earlyChain).then(va::startTask(0)).then(va::acquire(0)).then(va::pass(0, true))
    .then(va::settle(0)).then(va::startTask(1)).then(va::startTask(2)).then(va::acquire(1)).then(va::acquire(2))
    .then(va::pass(2, false)).then(va::settle(2)).then(va::startTask(3)).then(va::acquire(3))
    .then(va::ciReport(2, "pass")).then(va::lastDone(2)).then(va::pass(3, false)).then(va::settle(3))
    .then(va::lastDone(3)).then(va::ciReport(3, "pass")).then(va::merge(3)).expect(va::viol.contains("attestedMerge"))
  run adoptHeadReducedTest = vahr::initPlan(earlyChain).then(vahr::startTask(0)).then(vahr::acquire(0)).then(vahr::pass(0, true))
    .then(vahr::settle(0)).then(vahr::startTask(1)).then(vahr::startTask(2)).then(vahr::acquire(1)).then(vahr::acquire(2))
    .then(vahr::pass(2, false)).then(vahr::settle(2)).then(vahr::startTask(3)).then(vahr::acquire(3))
    .then(vahr::ciReport(2, "pass")).then(vahr::lastDone(2)).then(vahr::pass(3, false)).then(vahr::settle(3))
    .then(vahr::lastDone(3)).then(vahr::ciReport(3, "pass")).then(vahr::merge(3)).expect(vahr::viol.contains("attestedMerge"))

  // Task 2's last step starts its merger (merger-at-attested), and it waits there for task 0's attestation, which the
  // done tester never gives.
  run targetsDoneTest = vt::initPlan(afterAttester).then(vt::startTask(0)).then(vt::acquire(0)).then(vt::stop(0))
    .then(vt::restart(0)).then(vt::startTask(0)).then(vt::acquire(0)).then(vt::pass(0, true)).then(vt::settle(0))
    .then(vt::startTask(1)).then(vt::acquire(1)).then(vt::pass(1, false)).then(vt::settle(1)).then(vt::tellAttested(0))
    .then(vt::startTask(2)).then(vt::acquire(2)).then(vt::takeHead(1)).then(vt::ciReport(1, "pass")).then(vt::lastDone(1))
    .then(vt::reportDefect(1)).then(vt::ciReport(0, "fail")).then(vt::startFix(0)).then(vt::runFix(0))
    .then(vt::endFix(0, true)).then(vt::afterFix(0)).then(vt::ciReport(0, "pass")).then(vt::pass(2, false))
    .then(vt::settle(2)).then(vt::lastDone(2)).then(vt::ciReport(2, "pass")).expect(not(vt::completion))
  run targetsDoneReducedTest = vtr::initPlan(afterAttester).then(vtr::startTask(0)).then(vtr::acquire(0)).then(vtr::stop(0))
    .then(vtr::restart(0)).then(vtr::startTask(0)).then(vtr::acquire(0)).then(vtr::pass(0, true)).then(vtr::settle(0))
    .then(vtr::startTask(1)).then(vtr::acquire(1)).then(vtr::pass(1, false)).then(vtr::settle(1)).then(vtr::tellAttested(0))
    .then(vtr::startTask(2)).then(vtr::acquire(2)).then(vtr::takeHead(1)).then(vtr::ciReport(1, "pass")).then(vtr::lastDone(1))
    .then(vtr::reportDefect(1)).then(vtr::ciReport(0, "fail")).then(vtr::startFix(0)).then(vtr::runFix(0))
    .then(vtr::endFix(0, true)).then(vtr::afterFix(0)).then(vtr::ciReport(0, "pass")).then(vtr::pass(2, false))
    .then(vtr::settle(2)).then(vtr::lastDone(2)).then(vtr::ciReport(2, "pass")).expect(not(vtr::completion))

  // Finding 2: GitHub refuses the merge, and the second pass of the last step starts a second retro. Each pass of the
  // last step starts the merger before CI reports (merger-at-attested).
  run retroOnceTest = vo::initPlan(independent).then(vo::startTask(0)).then(vo::acquire(0))
    .then(vo::pass(0, true)).then(vo::settle(0)).then(vo::acquire(1)).then(vo::pass(1, false)).then(vo::settle(0))
    .then(vo::tellAttested(0)).then(vo::lastDone(0)).then(vo::ciReport(0, "pass")).then(vo::refuseMerge(0))
    .then(vo::acquire(0)).then(vo::pass(0, true)).then(vo::settle(0)).then(vo::acquire(1)).then(vo::pass(1, false))
    .then(vo::settle(0)).then(vo::tellAttested(0)).then(vo::lastDone(0)).then(vo::ciReport(0, "pass")).then(vo::merge(0))
    .expect(vo::state.retros.get(0) == 2 and vo::viol.contains("oneRetroPerMerge"))
  run retroOnceReducedTest = vor::initPlan(independent).then(vor::startTask(0)).then(vor::acquire(0))
    .then(vor::pass(0, true)).then(vor::settle(0)).then(vor::acquire(1)).then(vor::pass(1, false)).then(vor::settle(0))
    .then(vor::tellAttested(0)).then(vor::lastDone(0)).then(vor::ciReport(0, "pass")).then(vor::refuseMerge(0))
    .then(vor::acquire(0)).then(vor::pass(0, true)).then(vor::settle(0)).then(vor::acquire(1)).then(vor::pass(1, false))
    .then(vor::settle(0)).then(vor::tellAttested(0)).then(vor::lastDone(0)).then(vor::ciReport(0, "pass")).then(vor::merge(0))
    .expect(vor::state.retros.get(0) == 2 and vor::viol.contains("oneRetroPerMerge"))

  // Finding 8 (README.md, "Findings"): the acts of its counterexample of onlyAllowedStarts over the family, on plan
  // p6031. Task 1's tester runs again on the second implementer's commit (`confirm`), and it and task 0's tester both
  // fail task 1; with the rule dropped, one settle returns task 1 to its last implementation step, whose earlier tester
  // failed.
  run returnTogetherTest = vrt::initPlan(returnsTogether).then(vrt::startTask(2)).then(vrt::startTask(1))
    .then(vrt::acquire(4)).then(vrt::acquire(1)).then(vrt::pass(4, false)).then(vrt::settle(2))
    .then(vrt::ciReport(2, "pass")).then(vrt::lastDone(2)).then(vrt::pass(1, true)).then(vrt::settle(1))
    .then(vrt::acquire(2)).then(vrt::pass(2, false)).then(vrt::settle(1)).then(vrt::acquire(3))
    .then(vrt::reportFailure(3, Set(), 1)).then(vrt::settle(1)).then(vrt::acquire(2)).then(vrt::pass(2, false))
    .then(vrt::settle(1)).then(vrt::acquire(3)).then(vrt::pass(3, true)).then(vrt::settle(1)).then(vrt::startTask(0))
    .then(vrt::confirm(1, 1)).then(vrt::acquire(0)).then(vrt::acquire(2)).then(vrt::reportFailure(0, Set(1), -1))
    .then(vrt::reportFailure(2, Set(1), -1)).then(vrt::settle(0)).expect(vrt::viol.contains("onlyAllowedStarts"))
  run returnTogetherReducedTest = vrtr::initPlan(returnsTogether).then(vrtr::startTask(2)).then(vrtr::startTask(1))
    .then(vrtr::acquire(4)).then(vrtr::acquire(1)).then(vrtr::pass(4, false)).then(vrtr::settle(2))
    .then(vrtr::ciReport(2, "pass")).then(vrtr::lastDone(2)).then(vrtr::pass(1, true)).then(vrtr::settle(1))
    .then(vrtr::acquire(2)).then(vrtr::pass(2, false)).then(vrtr::settle(1)).then(vrtr::acquire(3))
    .then(vrtr::reportFailure(3, Set(), 1)).then(vrtr::settle(1)).then(vrtr::acquire(2)).then(vrtr::pass(2, false))
    .then(vrtr::settle(1)).then(vrtr::acquire(3)).then(vrtr::pass(3, true)).then(vrtr::settle(1))
    .then(vrtr::startTask(0)).then(vrtr::confirm(1, 1)).then(vrtr::acquire(0)).then(vrtr::acquire(2))
    .then(vrtr::reportFailure(0, Set(1), -1)).then(vrtr::reportFailure(2, Set(1), -1)).then(vrtr::settle(0))
    .expect(vrtr::viol.contains("onlyAllowedStarts"))

  // The same fault on a tester before every implementation step. This is p7056's observed prefix; dropping
  // v3-return-together makes its own failure name the last implementer instead of going on to the next step.
  // The final settle makes that implementer Ready before the earlier test passed again.
  run returnTogetherReplayTest = v3rf::initPlan(replayForward).then(v3rf::startTask(2)).then(v3rf::startTask(1))
    .then(v3rf::acquire(1)).then(v3rf::acquire(4)).then(v3rf::pass(1, false)).then(v3rf::settle(1))
    .then(v3rf::pass(4, false)).then(v3rf::settle(2)).then(v3rf::acquire(2)).then(v3rf::pass(2, false))
    .then(v3rf::settle(1)).then(v3rf::acquire(3)).then(v3rf::pass(3, true)).then(v3rf::settle(1))
    .then(v3rf::startTask(0)).then(v3rf::confirm(1, 0)).then(v3rf::acquire(0)).then(v3rf::acquire(1))
    .then(v3rf::reportFailure(0, Set(1), -1)).then(v3rf::reportFailure(1, Set(1), -1)).then(v3rf::settle(0))
    .expect(v3rf::viol.contains("onlyAllowedStarts"))
  run returnTogetherReplayReducedTest = v3rfr::initPlan(replayForward).then(v3rfr::startTask(2)).then(v3rfr::startTask(1))
    .then(v3rfr::acquire(1)).then(v3rfr::acquire(4)).then(v3rfr::pass(1, false)).then(v3rfr::settle(1))
    .then(v3rfr::acquire(2)).then(v3rfr::pass(4, false)).then(v3rfr::settle(2)).then(v3rfr::pass(2, false))
    .then(v3rfr::settle(1)).then(v3rfr::acquire(3)).then(v3rfr::pass(3, true)).then(v3rfr::settle(1))
    .then(v3rfr::startTask(0)).then(v3rfr::confirm(1, 0)).then(v3rfr::acquire(0)).then(v3rfr::acquire(1))
    .then(v3rfr::reportFailure(0, Set(1), -1)).then(v3rfr::reportFailure(1, Set(1), -1)).then(v3rfr::settle(0))
    .expect(v3rfr::viol.contains("onlyAllowedStarts"))

  // Finding 9 (README.md, "Findings"): its break of completion over the family, on plan p6031, by the acts of TLC's
  // counterexample, with the CI passes that reduction R1 gave there as CI's reports, and the owner's stop and later
  // version and a defect spent. Task 0's tester fails task 1 while a replay of task 1's tester is open (`confirm`):
  // with the rule dropped, the return sends task 1 to its last implementation step and leaves the replayed tester
  // Ready in its second group, and once task 1's last step passes again nothing can happen but the start of task 0's
  // merger (merger-at-attested).
  run returnEndsReplayTest = vre::initPlan(returnsTogether).then(vre::startTask(1)).then(vre::startTask(2))
    .then(vre::stop(0)).then(vre::restart(0)).then(vre::acquire(1)).then(vre::acquire(4)).then(vre::pass(1, true))
    .then(vre::settle(1)).then(vre::pass(4, false)).then(vre::settle(2)).then(vre::ciReport(2, "pass"))
    .then(vre::acquire(2)).then(vre::lastDone(2)).then(vre::reportDefect(2)).then(vre::pass(2, false))
    .then(vre::settle(1)).then(vre::acquire(3)).then(vre::pass(3, true)).then(vre::settle(1)).then(vre::startTask(0))
    .then(vre::confirm(1, 1)).then(vre::acquire(2)).then(vre::reportFailure(2, Set(1), -1)).then(vre::settle(1))
    .then(vre::acquire(1)).then(vre::pass(1, true)).then(vre::settle(1)).then(vre::acquire(2)).then(vre::pass(2, false))
    .then(vre::settle(1)).then(vre::acquire(3)).then(vre::acquire(0)).then(vre::pass(3, true)).then(vre::settle(1))
    .then(vre::confirm(1, 1)).then(vre::reportFailure(0, Set(1), -1)).then(vre::settle(0)).then(vre::acquire(3))
    .then(vre::pass(3, true)).then(vre::settle(1)).then(vre::rejoin(0)).then(vre::ciReport(1, "pass"))
    .then(vre::acquire(0)).then(vre::pass(0, false)).then(vre::settle(0)).then(vre::ciReport(0, "pass"))
    .then(vre::lastDone(0)).expect(not(vre::completion))
  run returnEndsReplayReducedTest = vrec::initPlan(returnsTogether).then(vrec::startTask(1)).then(vrec::startTask(2))
    .then(vrec::stop(0)).then(vrec::restart(0)).then(vrec::acquire(1)).then(vrec::acquire(4))
    .then(vrec::pass(1, true)).then(vrec::settle(1)).then(vrec::pass(4, false)).then(vrec::settle(2))
    .then(vrec::ciReport(2, "pass")).then(vrec::acquire(2)).then(vrec::lastDone(2)).then(vrec::reportDefect(2))
    .then(vrec::pass(2, false)).then(vrec::settle(1)).then(vrec::acquire(3)).then(vrec::pass(3, true))
    .then(vrec::settle(1)).then(vrec::startTask(0)).then(vrec::confirm(1, 1)).then(vrec::acquire(2))
    .then(vrec::reportFailure(2, Set(1), -1)).then(vrec::settle(1)).then(vrec::acquire(1)).then(vrec::pass(1, true))
    .then(vrec::settle(1)).then(vrec::acquire(2)).then(vrec::pass(2, false)).then(vrec::settle(1))
    .then(vrec::acquire(3)).then(vrec::acquire(0)).then(vrec::pass(3, true)).then(vrec::settle(1))
    .then(vrec::confirm(1, 1)).then(vrec::reportFailure(0, Set(1), -1)).then(vrec::settle(0)).then(vrec::acquire(3))
    .then(vrec::pass(3, true)).then(vrec::settle(1)).then(vrec::rejoin(0)).then(vrec::ciReport(1, "pass"))
    .then(vrec::acquire(0)).then(vrec::pass(0, false)).then(vrec::settle(0)).then(vrec::ciReport(0, "pass"))
    .then(vrec::lastDone(0)).expect(not(vrec::completion))

  // Task 3 needs part 2 of task 0, which its sub-owner adds only after a return. Part 1 runs, task 0 merges, and
  // task 3 never starts: once the owner's stop and later version and the defect are spent, nothing can happen.
  run refuseNeedsPartTest = rp::initPlan(needsAddedPart).then(rp::startTask(0)).then(rp::startTask(1))
    .then(rp::acquire(0)).then(rp::stop(3)).then(rp::restart(3)).then(rp::pass(0, true)).then(rp::settle(1))
    .then(rp::acquire(1)).then(rp::pass(1, false)).then(rp::settle(1)).then(rp::tellAttested(1))
    .then(rp::ciReport(1, "pass")).then(rp::lastDone(1)).then(rp::subReport(0)).then(rp::lastDone(0))
    .then(rp::ciReport(0, "pass")).then(rp::merge(0)).then(rp::reportDefect(0))
    .expect(rp::mergeIssue(rp::state, 0) == -2 and
      rp::enabledWork(rp::state).contains(("endMerger", rp::arg(0))))
    .then(startNeedsPartChild).then(finishNeedsPartChild)
    .expect(rp::state.closed.contains(-2) and rp::state.phase.get(3) == rp::Wait and
      not(rp::canStartTask(rp::state, 3)) and not(rp::state.closed.contains(0)))
    .expect(not(rp::completion))
  // Under REDUCE_ALL, report before the CI pass: after the merge, Legion closes child -2 first.
  run refuseNeedsPartReducedTest = rpr::initPlan(needsAddedPart).then(rpr::startTask(0)).then(rpr::startTask(1))
    .then(rpr::acquire(0)).then(rpr::stop(3)).then(rpr::restart(3)).then(rpr::pass(0, true)).then(rpr::settle(1))
    .then(rpr::acquire(1)).then(rpr::pass(1, false)).then(rpr::settle(1)).then(rpr::tellAttested(1))
    .then(rpr::ciReport(1, "pass")).then(rpr::lastDone(1)).then(rpr::subReport(0)).then(rpr::lastDone(0))
    .expect(rpr::enabledWork(rpr::state).contains(("reportDefect", rpr::arg(0))))
    .then(rpr::reportDefect(0))
    .expect(rpr::state.defects == Set({ id: 0, issue: -2, kind: "role", task: 0, runId: 0,
      check: (-1, -1), by: "role", state: "waiting", at: -1, work: Map() }))
    .then(rpr::ciReport(0, "pass")).then(rpr::merge(0))
    .expect(rpr::mergeIssue(rpr::state, 0) == -2 and
      rpr::enabledWork(rpr::state).contains(("endMerger", rpr::arg(0))))
    .then(startNeedsPartChildReduced).then(finishNeedsPartChildReduced)
    .expect(rpr::state.closed.contains(-2) and rpr::state.phase.get(3) == rpr::Wait and
      not(rpr::canStartTask(rpr::state, 3)) and not(rpr::state.closed.contains(0)))
    .expect(not(rpr::completion))

  run refuseStepsAndOwnerTest = ro::initPlan(ownerAndImplementation).then(ro::startTask(0)).then(ro::stop(0))
    .then(ro::restart(0)).then(ro::startTask(0)).then(ro::subReport(0)).then(ro::ciReport(0, "pass"))
    .expect(not(ro::completion))
  run refuseStepsAndOwnerReducedTest = ror::initPlan(ownerAndImplementation).then(ror::startTask(0)).then(ror::stop(0))
    .then(ror::restart(0)).then(ror::startTask(0)).then(ror::subReport(0)).then(ror::ciReport(0, "pass"))
    .expect(not(ror::completion))

  run refuseUnattestedTest = ru::initPlan(noAttester).then(ru::startTask(0)).then(ru::acquire(0)).then(ru::pass(0, true))
    .then(ru::settle(0)).then(ru::lastDone(0)).then(ru::ciReport(0, "pass")).then(ru::merge(0))
    .expect(Set("attestedDone", "attestedMerge").subseteq(ru::viol))
  run refuseUnattestedReducedTest = rur::initPlan(noAttester).then(rur::startTask(0)).then(rur::acquire(0)).then(rur::pass(0, true))
    .then(rur::settle(0)).then(rur::lastDone(0)).then(rur::ciReport(0, "pass")).then(rur::merge(0))
    .expect(Set("attestedDone", "attestedMerge").subseteq(rur::viol))

  run refuseWaitCycleTest = rw::initPlan(mergeCycle).then(rw::startTask(0)).then(rw::startTask(1)).then(rw::acquire(0))
    .then(rw::acquire(1)).then(rw::stop(0)).then(rw::restart(0)).then(rw::startTask(0)).then(rw::acquire(0))
    .then(rw::pass(0, true)).then(rw::settle(0)).then(rw::pass(1, true)).then(rw::settle(1))
    .then(rw::ciReport(0, "pass")).then(rw::ciReport(1, "pass")).expect(not(rw::completion))
  run refuseWaitCycleReducedTest = rwr::initPlan(mergeCycle).then(rwr::startTask(0)).then(rwr::startTask(1)).then(rwr::acquire(0))
    .then(rwr::acquire(1)).then(rwr::stop(0)).then(rwr::restart(0)).then(rwr::startTask(0)).then(rwr::acquire(0))
    .then(rwr::pass(0, true)).then(rwr::settle(0)).then(rwr::pass(1, true)).then(rwr::settle(1))
    .then(rwr::ciReport(0, "pass")).then(rwr::ciReport(1, "pass")).expect(not(rwr::completion))

  run disableSubReportTest = asr::initPlan(nested).then(asr::startTask(0)).then(asr::startTask(1)).then(asr::acquire(0))
    .then(asr::stop(0)).then(asr::restart(0)).then(asr::startTask(0)).then(asr::startTask(1)).then(asr::acquire(0))
    .then(asr::pass(0, true)).then(asr::settle(1)).then(asr::acquire(1)).then(asr::pass(1, false)).then(asr::settle(1))
    .then(asr::tellAttested(1)).then(asr::startTask(2)).then(asr::acquire(2)).then(asr::ciReport(1, "pass"))
    .then(asr::lastDone(1)).then(asr::pass(2, true)).then(asr::settle(2)).then(asr::acquire(3)).then(asr::pass(3, false))
    .then(asr::settle(2)).then(asr::tellAttested(2)).then(asr::ciReport(2, "pass")).then(asr::lastDone(2))
    .then(asr::reportDefect(2)).then(asr::ciReport(0, "pass"))
    .expect(not(asr::completion) and not(asr::didSubReport))
  run disableSubReportReducedTest = asrr::initPlan(nested).then(asrr::startTask(0)).then(asrr::startTask(1)).then(asrr::acquire(0))
    .then(asrr::stop(0)).then(asrr::restart(0)).then(asrr::startTask(0)).then(asrr::startTask(1)).then(asrr::acquire(0))
    .then(asrr::pass(0, true)).then(asrr::settle(1)).then(asrr::acquire(1)).then(asrr::pass(1, false)).then(asrr::settle(1))
    .then(asrr::tellAttested(1)).then(asrr::startTask(2)).then(asrr::acquire(2)).then(asrr::ciReport(1, "pass"))
    .then(asrr::lastDone(1)).then(asrr::pass(2, true)).then(asrr::settle(2)).then(asrr::acquire(3)).then(asrr::pass(3, false))
    .then(asrr::settle(2)).then(asrr::tellAttested(2)).then(asrr::ciReport(2, "pass")).then(asrr::lastDone(2))
    .then(asrr::reportDefect(2)).then(asrr::ciReport(0, "pass"))
    .expect(not(asrr::completion) and not(asrr::didSubReport))

  // On multitarget, the plan of the fixture done-target-restart, the owner stops task 0 with a later version
  // left, and no restart is offered.
  run disableRestartTest = ar::initPlan(multitarget).then(ar::startTask(0)).then(ar::startTask(1))
    .then(ar::acquire(0)).then(ar::acquire(1)).then(ar::stop(0)).expect(not(ar::restartable))
  run disableRestartReducedTest = arr::initPlan(multitarget).then(arr::startTask(0)).then(arr::startTask(1))
    .then(arr::acquire(0)).then(arr::acquire(1)).then(arr::stop(0)).expect(not(arr::restartable))

  // Case 1 of the comparison of root spec version 40 with the model's variant4 (workflow_test.qnt, case1), by its acts
  // with the merger's start of task 2 (merger-at-attested) in the order that the reduction keeps. The restarted
  // tester fails only task 0, which is done: with the rule dropped it records no pass on task 1, which is never done,
  // and task 2 waits at its merge once the owner's stop and later version and the defect are spent.
  run failRecordsVerdictsTest = frv::initPlan(multitarget).then(frv::startTask(0)).then(frv::startTask(1))
    .then(frv::acquire(0)).then(frv::acquire(1)).then(frv::pass(0, true)).then(frv::settle(0)).then(frv::pass(1, true))
    .then(frv::settle(1)).then(frv::startTask(2)).then(frv::acquire(2)).then(frv::pass(2, false)).then(frv::settle(2))
    .then(frv::tellAttested(0)).then(frv::tellAttested(1)).then(frv::lastDone(2)).then(frv::ciReport(0, "pass"))
    .then(frv::lastDone(0)).then(frv::stop(2)).then(frv::restart(2)).then(frv::startTask(2)).then(frv::acquire(2))
    .then(frv::reportFailure(2, Set(0), -1)).then(frv::settle(2)).then(frv::lastDone(2)).then(frv::reportDefect(0))
    .then(frv::ciReport(1, "pass")).then(frv::ciReport(2, "pass")).expect(not(frv::completion))
  run failRecordsVerdictsReducedTest = frvr::initPlan(multitarget).then(frvr::startTask(0)).then(frvr::startTask(1))
    .then(frvr::acquire(0)).then(frvr::acquire(1)).then(frvr::pass(0, true)).then(frvr::settle(0))
    .then(frvr::pass(1, true)).then(frvr::settle(1)).then(frvr::startTask(2)).then(frvr::acquire(2))
    .then(frvr::pass(2, false)).then(frvr::settle(2)).then(frvr::tellAttested(0)).then(frvr::tellAttested(1))
    .then(frvr::lastDone(2)).then(frvr::ciReport(0, "pass")).then(frvr::lastDone(0)).then(frvr::stop(2))
    .then(frvr::restart(2)).then(frvr::startTask(2)).then(frvr::acquire(2)).then(frvr::reportFailure(2, Set(0), -1))
    .then(frvr::settle(2)).then(frvr::lastDone(2)).then(frvr::reportDefect(0)).then(frvr::ciReport(1, "pass"))
    .then(frvr::ciReport(2, "pass")).expect(not(frvr::completion))

  // Case 2 of that comparison (workflow_test.qnt, case2), by its acts, and reduced with each move of Legion first,
  // where task 1's tester runs again at its second implementer's commit (`confirm`) before CI fails. Task 1's fix
  // pushes, and its second way returns task 1 to its tester; with the rule dropped that return leaves task 1 out of
  // rework, so task 0's tester's failure returns task 1 again, to its second implementation step, which is Ready
  // before its tester passed.
  run returnSharesReworkTest = rsw::initPlan(returnsTogether).then(rsw::startTask(1)).then(rsw::startTask(2))
    .then(rsw::acquire(1)).then(rsw::acquire(4)).then(rsw::pass(1, true)).then(rsw::settle(1)).then(rsw::pass(4, false))
    .then(rsw::settle(2)).then(rsw::acquire(2)).then(rsw::pass(2, false)).then(rsw::settle(1)).then(rsw::acquire(3))
    .then(rsw::pass(3, true)).then(rsw::settle(1)).then(rsw::startTask(0)).then(rsw::acquire(0))
    .then(rsw::ciReport(1, "fail")).then(rsw::startFix(1)).then(rsw::runFix(1)).then(rsw::endFix(1, true))
    .then(rsw::afterFix(1)).then(rsw::reportFailure(0, Set(1), -1)).then(rsw::settle(0))
    .expect(not(rsw::onlyAllowedStarts))
  run returnSharesReworkReducedTest = rswr::initPlan(returnsTogether).then(rswr::startTask(1)).then(rswr::startTask(2))
    .then(rswr::acquire(1)).then(rswr::acquire(4)).then(rswr::pass(1, true)).then(rswr::settle(1))
    .then(rswr::acquire(2)).then(rswr::pass(4, false)).then(rswr::settle(2)).then(rswr::pass(2, false))
    .then(rswr::settle(1)).then(rswr::acquire(3)).then(rswr::pass(3, true)).then(rswr::settle(1))
    .then(rswr::startTask(0)).then(rswr::confirm(1, 1)).then(rswr::acquire(0)).then(rswr::acquire(2))
    .then(rswr::pass(2, false)).then(rswr::settle(1)).then(rswr::ciReport(1, "fail")).then(rswr::startFix(1))
    .then(rswr::runFix(1)).then(rswr::endFix(1, true)).then(rswr::afterFix(1)).then(rswr::acquire(2))
    .then(rswr::reportFailure(0, Set(1), -1)).then(rswr::settle(0)).expect(not(rswr::onlyAllowedStarts))

  // A valid version first changes task 2's wait. The earlier workflow then pushes task 0's implementation.
  // With version-wait-cycle dropped, the next version is accepted and both separate merges wait in a cycle.
  run versionWaitCycleTest = vwc::initSetup(VERSION_CYCLE.with("reduce", false))
    .then(vwc::startTask(0)).then(vwc::startTask(1)).then(vwc::acquire(0)).then(vwc::acquire(1))
    .then(vwc::proposeVersion).then(vwc::pass(0, true)).then(vwc::settle(0)).then(vwc::ciReport(0, "pass"))
    .then(vwc::proposeVersion).then(vwc::pass(1, true)).then(vwc::settle(1)).then(vwc::ciReport(1, "pass"))
    .expect(not(vwc::completion))
  run versionWaitCycleReducedTest = vwcr::initSetup(VERSION_CYCLE)
    .then(vwcr::startTask(0)).then(vwcr::startTask(1)).then(vwcr::acquire(0)).then(vwcr::acquire(1))
    .then(vwcr::proposeVersion).then(vwcr::pass(0, true)).then(vwcr::settle(0)).then(versionCiPassed(0))
    .then(vwcr::proposeVersion).then(vwcr::pass(1, true)).then(vwcr::settle(1)).then(versionCiPassed(1))
    .expect(not(vwcr::completion))

  run versionAddedCycleTest = vac::initSetup(VERSION_ADD_CYCLE.with("reduce", false))
    .then(vac::startTask(0)).then(vac::startTask(1)).then(vac::acquire(0)).then(vac::acquire(1))
    .then(vac::pass(0, true)).then(vac::settle(0)).then(vac::ciReport(0, "pass")).then(vac::proposeVersion)
    .then(vac::pass(1, true)).then(vac::settle(1)).then(vac::startTask(3)).then(vac::acquire(3))
    .then(vac::ciReport(1, "pass")).then(vac::pass(3, false)).then(vac::settle(3)).then(vac::lastDone(3))
    .then(vac::ciReport(3, "pass")).expect(not(vac::completion))
  run versionAddedCycleReducedTest = vacr::initSetup(VERSION_ADD_CYCLE)
    .then(vacr::startTask(0)).then(vacr::startTask(1)).then(vacr::acquire(0)).then(vacr::acquire(1))
    .then(vacr::pass(0, true)).then(vacr::settle(0)).then(addedVersionCiPassed(0)).then(vacr::proposeVersion)
    .then(vacr::pass(1, true)).then(vacr::settle(1)).then(vacr::startTask(3)).then(vacr::acquire(3))
    .then(addedVersionCiPassed(1)).then(vacr::pass(3, false)).then(vacr::settle(3)).then(vacr::lastDone(3))
    .then(addedVersionCiPassed(3)).expect(not(vacr::completion))
  // Each removal is an offered owner action with the rule enabled or dropped. Only acceptance differs.
  run versionEditableTest = ved::initSetup(VERSION_EDITABLE.with("reduce", false))
    .then(ved::startTask(0)).then(ved::acquire(0)).then(ved::proposeVersion).expect(not(ved::versionEditable))
  run versionEditableReducedTest = vedr::initSetup(VERSION_EDITABLE)
    .then(vedr::startTask(0)).then(vedr::startTask(1)).then(vedr::acquire(0))
    .then(vedr::proposeVersion).expect(not(vedr::versionEditable))
  run versionOwnedTest = von::initSetup(VERSION_OWNER.with("reduce", false))
    .then(von::startTask(0)).then(von::acquire(0)).then(von::proposeVersion).expect(not(von::versionOwned))
  run versionOwnedReducedTest = vonr::initSetup(VERSION_OWNER)
    .then(vonr::startTask(0)).then(vonr::acquire(0))
    .then(vonr::proposeVersion).expect(not(vonr::versionOwned))
  run versionReferencesTest = vrf::initSetup(VERSION_REFERENCE.with("reduce", false))
    .then(vrf::startTask(2)).then(vrf::acquire(2)).then(vrf::proposeVersion).expect(not(vrf::versionReferences))
  run versionReferencesReducedTest = vrfr::initSetup(VERSION_REFERENCE)
    .then(vrfr::startTask(2)).then(vrfr::acquire(2)).then(vrfr::proposeVersion).expect(not(vrfr::versionReferences))
}
