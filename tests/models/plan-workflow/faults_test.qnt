// Each planted fault's counterexample, by fixed actions, on the unreduced model and on
// the reduced one (REDUCE: Legion's own actions run to quiescence before any other).
// Each sequence fires every enabled Legion action before an agent's, the environment's
// or the owner's act, so the same actions reach the violation in both instances.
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
  import workflow(PLANS = examplePlans, TEXTS = Set("approved"), SETUPS = List(), DROP = "fix-step-order", FOCUS = "",
    REDUCE = true, REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1,
    STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as fsc from "./workflow"
  import fault_basis(POLICY = "approved", FAULT = "fix-only-push", REDUCED = false, CI_FAILURES = 1) as fp from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "fix-only-push", REDUCED = true, CI_FAILURES = 1) as fpr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "own-pass", REDUCED = false, CI_FAILURES = 1) as op from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "own-pass", REDUCED = true, CI_FAILURES = 1) as opr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "return-destination", REDUCED = false, CI_FAILURES = 1) as rd from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "return-destination", REDUCED = true, CI_FAILURES = 1) as rdr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "group-reported", REDUCED = false, CI_FAILURES = 1) as gr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "group-reported", REDUCED = true, CI_FAILURES = 1) as grr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "default-common-head", REDUCED = false, CI_FAILURES = 1) as dh from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "default-common-head", REDUCED = true, CI_FAILURES = 1) as dhr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "preserve-done", REDUCED = false, CI_FAILURES = 1) as pd from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "preserve-done", REDUCED = true, CI_FAILURES = 1) as pdr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "rejoin-repaired", REDUCED = false, CI_FAILURES = 1) as rr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "rejoin-repaired", REDUCED = true, CI_FAILURES = 1) as rrr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "repeat-attestation", REDUCED = false, CI_FAILURES = 1) as ra from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "repeat-attestation", REDUCED = true, CI_FAILURES = 1) as rar from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "take-offer", REDUCED = false, CI_FAILURES = 1) as tk from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "take-offer", REDUCED = true, CI_FAILURES = 1) as tkr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "all-attesters", REDUCED = false, CI_FAILURES = 1) as aa from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "all-attesters", REDUCED = true, CI_FAILURES = 1) as aar from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "early-inputs", REDUCED = false, CI_FAILURES = 1) as ei from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "early-inputs", REDUCED = true, CI_FAILURES = 1) as eir from "./faults"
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
  import fault_basis(POLICY = "variant", FAULT = "v-confirm-stale", REDUCED = false, CI_FAILURES = 1) as vc from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-confirm-stale", REDUCED = true, CI_FAILURES = 1) as vcr from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-substitute", REDUCED = false, CI_FAILURES = 1) as vs from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-substitute", REDUCED = true, CI_FAILURES = 1) as vsr from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-late-defect", REDUCED = false, CI_FAILURES = 1) as vl from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-late-defect", REDUCED = true, CI_FAILURES = 1) as vlr from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-serialize-joined", REDUCED = false, CI_FAILURES = 1) as vj from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-serialize-joined", REDUCED = true, CI_FAILURES = 1) as vjr from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-notify-head", REDUCED = false, CI_FAILURES = 1) as vn from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-notify-head", REDUCED = true, CI_FAILURES = 1) as vnr from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-adopt-head", REDUCED = false, CI_FAILURES = 1) as va from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-adopt-head", REDUCED = true, CI_FAILURES = 1) as vahr from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-targets-done", REDUCED = false, CI_FAILURES = 1) as vt from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-targets-done", REDUCED = true, CI_FAILURES = 1) as vtr from "./faults"
  import fault_basis(POLICY = "variant2", FAULT = "v2-return-earlier", REDUCED = false, CI_FAILURES = 1) as ve from "./faults"
  import fault_basis(POLICY = "variant2", FAULT = "v2-return-earlier", REDUCED = true, CI_FAILURES = 1) as ver from "./faults"
  // v2-retro-once needs GitHub's refusal of a merge, which fault_basis does not forward: workflow.qnt bound as
  // fault_basis binds it, unreduced and reduced.
  import plan_form.REDUCE_ALL from "./plan_form"
  import workflow(PLANS = examplePlans, TEXTS = Set("variant2"), SETUPS = List(), DROP = "v2-retro-once", FOCUS = "",
    REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1,
    VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as vo from "./workflow"
  import workflow(PLANS = examplePlans, TEXTS = Set("variant2"), SETUPS = List(), DROP = "v2-retro-once", FOCUS = "",
    REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1,
    VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as vor from "./workflow"
  import fault_basis(POLICY = "variant2", FAULT = "v2-ci-stop", REDUCED = false, CI_FAILURES = 1) as vcs from "./faults"
  import fault_basis(POLICY = "variant2", FAULT = "v2-ci-stop", REDUCED = true, CI_FAILURES = 1) as vcsr from "./faults"
  // v3-return-together runs plan p6031 (examples.qnt, `returnsTogether`), which is no plan of examplePlans that
  // fault_basis binds: workflow.qnt bound as fault_basis binds it, on that plan, unreduced and reduced.
  import workflow(PLANS = [returnsTogether], TEXTS = Set("variant3"), SETUPS = List(), DROP = "v3-return-together",
    FOCUS = "", REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1,
    STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as vrt from "./workflow"
  import workflow(PLANS = [returnsTogether], TEXTS = Set("variant3"), SETUPS = List(), DROP = "v3-return-together",
    FOCUS = "", REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1,
    STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as vrtr from "./workflow"
  // v4-return-ends-replay runs plan p6031 too: workflow.qnt bound as fault_basis binds it, on that plan, unreduced,
  // and reduced under the scope `chains+uncoded`, the deeper run's, in which TLC found the break (finding 9). Under
  // `all`, where `acquire` runs to quiescence, the replayed tester starts as soon as its replay opens, before task 0's
  // failure can return task 1, so these acts are not open to that scope.
  import workflow(PLANS = [returnsTogether], TEXTS = Set("variant4"), SETUPS = List(), DROP = "v4-return-ends-replay",
    FOCUS = "", REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1,
    STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as vre from "./workflow"
  import workflow(PLANS = [returnsTogether], TEXTS = Set("variant4"), SETUPS = List(), DROP = "v4-return-ends-replay",
    FOCUS = "", REDUCE = true, REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 1, CLEANUPS = 1,
    MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as vrec from "./workflow"
  import fault_basis(POLICY = "approved", FAULT = "refuse-cycle", REDUCED = false, CI_FAILURES = 1) as rc from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-cycle", REDUCED = true, CI_FAILURES = 1) as rcr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-needs-part", REDUCED = false, CI_FAILURES = 1) as rp from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-needs-part", REDUCED = true, CI_FAILURES = 1) as rpr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-steps-and-owner", REDUCED = false, CI_FAILURES = 1) as ro from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-steps-and-owner", REDUCED = true, CI_FAILURES = 1) as ror from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-unattested", REDUCED = false, CI_FAILURES = 1) as ru from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-unattested", REDUCED = true, CI_FAILURES = 1) as rur from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-attester-keyed", REDUCED = false, CI_FAILURES = 1) as rk from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-attester-keyed", REDUCED = true, CI_FAILURES = 1) as rkr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-merge-wait", REDUCED = false, CI_FAILURES = 1) as rm from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-merge-wait", REDUCED = true, CI_FAILURES = 1) as rmr from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "refuse-wait-cycle", REDUCED = false, CI_FAILURES = 1) as rw from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "refuse-wait-cycle", REDUCED = true, CI_FAILURES = 1) as rwr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "action-subReport", REDUCED = false, CI_FAILURES = 1) as asr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "action-subReport", REDUCED = true, CI_FAILURES = 1) as asrr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "action-restart", REDUCED = false, CI_FAILURES = 1) as ar from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "action-restart", REDUCED = true, CI_FAILURES = 1) as arr from "./faults"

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

  run ownPassTest = op::initPlan(ineligible).then(op::startTask(0)).then(op::acquire(0))
    .then(op::pass(0, true)).then(op::settle(0)).then(op::acquire(1)).then(op::acquire(2))
    .then(op::pass(1, false)).expect(op::viol.contains("noOwnPass"))
  run ownPassReducedTest = opr::initPlan(ineligible).then(opr::startTask(0)).then(opr::acquire(0))
    .then(opr::pass(0, true)).then(opr::settle(0)).then(opr::acquire(1)).then(opr::acquire(2))
    .then(opr::pass(1, false)).expect(opr::viol.contains("noOwnPass"))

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

  // Task 0 merges while task 1 runs, which keeps the issue open; the owner then stops task 0.
  run preserveDoneTest = pd::initPlan(shared).then(pd::startTask(0)).then(pd::startTask(1)).then(pd::acquire(0))
    .then(pd::pass(0, false)).then(pd::settle(0)).then(pd::acquire(1)).then(pd::ciReport(0, "pass"))
    .then(pd::lastDone(0)).then(pd::merge(0)).then(pd::stop(0)).expect(pd::viol.contains("doneStays"))
  run preserveDoneReducedTest = pdr::initPlan(shared).then(pdr::startTask(0)).then(pdr::startTask(1)).then(pdr::acquire(0))
    .then(pdr::pass(0, false)).then(pdr::settle(0)).then(pdr::acquire(1)).then(pdr::ciReport(0, "pass"))
    .then(pdr::lastDone(0)).then(pdr::merge(0)).then(pdr::stop(0)).expect(pdr::viol.contains("doneStays"))

  run prematureRejoinTest = rr::initPlan(lateReturn).then(rr::startTask(0)).then(rr::acquire(0))
    .then(rr::stop(0)).then(rr::restart(0)).then(rr::startTask(0)).then(rr::acquire(0)).then(rr::pass(0, true))
    .then(rr::settle(0)).then(rr::startTask(1)).then(rr::acquire(1)).then(rr::reportFailure(1, Set(0), -1))
    .then(rr::settle(1)).then(rr::rejoin(1)).then(rr::acquire(1)).then(rr::acquire(0)).then(rr::pass(1, false))
    .then(rr::settle(1)).then(rr::acquire(2)).then(rr::pass(0, true)).then(rr::settle(0)).then(rr::pass(2, false))
    .then(rr::settle(1)).then(rr::ciReport(1, "pass")).then(rr::ciReport(0, "pass")).expect(not(rr::completion))
  run prematureRejoinReducedTest = rrr::initPlan(lateReturn).then(rrr::startTask(0)).then(rrr::acquire(0))
    .then(rrr::stop(0)).then(rrr::restart(0)).then(rrr::startTask(0)).then(rrr::acquire(0)).then(rrr::pass(0, true))
    .then(rrr::settle(0)).then(rrr::startTask(1)).then(rrr::acquire(1)).then(rrr::reportFailure(1, Set(0), -1))
    .then(rrr::settle(1)).then(rrr::rejoin(1)).then(rrr::acquire(1)).then(rrr::acquire(0)).then(rrr::pass(1, false))
    .then(rrr::settle(1)).then(rrr::acquire(2)).then(rrr::pass(0, true)).then(rrr::settle(0)).then(rrr::pass(2, false))
    .then(rrr::settle(1)).then(rrr::ciReport(1, "pass")).then(rrr::ciReport(0, "pass")).expect(not(rrr::completion))

  // Legion tells task 0's head though no failed attestation of it passed again: nothing changes, so the
  // step does not make the measure smaller, and Legion can tell it again without end.
  run repeatAttestationTest = ra::initPlan(earlyPlan).then(ra::tellAttested(0))
    .expect(ra::viol.contains("measure"))
  run repeatAttestationReducedTest = rar::initPlan(earlyPlan).then(rar::tellAttested(0))
    .expect(rar::viol.contains("measure"))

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

  run earlyInputsTest = ei::initPlan(earlyChain).then(ei::startTask(0)).then(ei::acquire(0)).then(ei::pass(0, true))
    .then(ei::settle(0)).then(ei::startTask(1)).then(ei::startTask(2)).then(ei::acquire(1)).then(ei::acquire(2))
    .then(ei::pass(2, false)).then(ei::settle(2)).then(ei::startTask(3)).then(ei::acquire(3))
    .then(ei::ciReport(2, "pass")).then(ei::lastDone(2)).then(ei::pass(3, false)).then(ei::settle(3))
    .then(ei::ciReport(3, "pass")).then(ei::lastDone(3)).then(ei::merge(3)).expect(ei::viol.contains("attestedMerge"))
  run earlyInputsReducedTest = eir::initPlan(earlyChain).then(eir::startTask(0)).then(eir::acquire(0)).then(eir::pass(0, true))
    .then(eir::settle(0)).then(eir::startTask(1)).then(eir::startTask(2)).then(eir::acquire(1)).then(eir::acquire(2))
    .then(eir::pass(2, false)).then(eir::settle(2)).then(eir::startTask(3)).then(eir::acquire(3))
    .then(eir::ciReport(2, "pass")).then(eir::lastDone(2)).then(eir::pass(3, false)).then(eir::settle(3))
    .then(eir::ciReport(3, "pass")).then(eir::lastDone(3)).then(eir::merge(3)).expect(eir::viol.contains("attestedMerge"))

  // Task 0's fix waits while its implementer implements task 1; task 0 merges meanwhile.
  run noOpenFixTest = nf::initPlan(sharedImplementer).then(nf::startTask(0)).then(nf::startTask(1))
    .then(nf::acquire(0)).then(nf::pass(0, true)).then(nf::settle(0)).then(nf::acquire(1)).then(nf::acquire(2))
    .then(nf::ciReport(0, "fail")).then(nf::startFix(0)).then(nf::pass(1, true)).then(nf::settle(0))
    .then(nf::ciReport(0, "pass")).then(nf::lastDone(0)).then(nf::merge(0)).then(nf::pass(2, true))
    .then(nf::runFix(0)).then(nf::settle(1)).then(nf::acquire(3)).then(nf::endFix(0, true)).then(nf::afterFix(0))
    .expect(nf::viol.contains("doneStays"))
  run noOpenFixReducedTest = nfr::initPlan(sharedImplementer).then(nfr::startTask(0)).then(nfr::startTask(1))
    .then(nfr::acquire(0)).then(nfr::pass(0, true)).then(nfr::settle(0)).then(nfr::acquire(1)).then(nfr::acquire(2))
    .then(nfr::ciReport(0, "fail")).then(nfr::startFix(0)).then(nfr::pass(1, true)).then(nfr::settle(0))
    .then(nfr::ciReport(0, "pass")).then(nfr::lastDone(0)).then(nfr::merge(0)).then(nfr::pass(2, true))
    .then(nfr::runFix(0)).then(nfr::settle(1)).then(nfr::acquire(3)).then(nfr::endFix(0, true)).then(nfr::afterFix(0))
    .expect(nfr::viol.contains("doneStays"))

  run currentCiTest = cc::initPlan(stopped).then(cc::startTask(0)).then(cc::acquire(0)).then(cc::stop(0))
    .then(cc::restart(0)).then(cc::startTask(0)).then(cc::acquire(0)).then(cc::pass(0, false)).then(cc::settle(0))
    .then(cc::lastDone(0)).then(cc::reportDefect(0)).then(cc::merge(0)).then(cc::nextChange)
    .expect(not(cc::completion))
  run currentCiReducedTest = ccr::initPlan(stopped).then(ccr::startTask(0)).then(ccr::acquire(0)).then(ccr::stop(0))
    .then(ccr::restart(0)).then(ccr::startTask(0)).then(ccr::acquire(0)).then(ccr::pass(0, false)).then(ccr::settle(0))
    .then(ccr::lastDone(0)).then(ccr::reportDefect(0)).then(ccr::merge(0)).then(ccr::nextChange)
    .expect(not(ccr::completion))

  run separateMergeTest = sm::initPlan(earlyChain).then(sm::startTask(0)).then(sm::acquire(0)).then(sm::pass(0, true))
    .then(sm::settle(0)).then(sm::startTask(1)).then(sm::startTask(2)).then(sm::acquire(1)).then(sm::acquire(2))
    .then(sm::pass(1, false)).then(sm::settle(1)).then(sm::ciReport(0, "pass")).then(sm::lastDone(0))
    .then(sm::merge(0)).expect(sm::viol.contains("mergeOrder"))
  run separateMergeReducedTest = smr::initPlan(earlyChain).then(smr::startTask(0)).then(smr::acquire(0)).then(smr::pass(0, true))
    .then(smr::settle(0)).then(smr::startTask(1)).then(smr::startTask(2)).then(smr::acquire(1)).then(smr::acquire(2))
    .then(smr::pass(1, false)).then(smr::settle(1)).then(smr::ciReport(0, "pass")).then(smr::lastDone(0))
    .then(smr::merge(0)).expect(smr::viol.contains("mergeOrder"))

  run mergeNeedsTest = mn::initPlan(earlyPlan).then(mn::startTask(0)).then(mn::acquire(0)).then(mn::pass(0, true))
    .then(mn::settle(0)).then(mn::startTask(1)).then(mn::startTask(2)).then(mn::acquire(1)).then(mn::acquire(2))
    .then(mn::pass(1, false)).then(mn::settle(1)).then(mn::ciReport(1, "pass")).then(mn::lastDone(1))
    .then(mn::merge(1)).expect(mn::viol.contains("mergeOrder"))
  run mergeNeedsReducedTest = mnr::initPlan(earlyPlan).then(mnr::startTask(0)).then(mnr::acquire(0)).then(mnr::pass(0, true))
    .then(mnr::settle(0)).then(mnr::startTask(1)).then(mnr::startTask(2)).then(mnr::acquire(1)).then(mnr::acquire(2))
    .then(mnr::pass(1, false)).then(mnr::settle(1)).then(mnr::ciReport(1, "pass")).then(mnr::lastDone(1))
    .then(mnr::merge(1)).expect(mnr::viol.contains("mergeOrder"))

  run mergeRetroTest = mr::initPlan(stopped).then(mr::startTask(0)).then(mr::acquire(0)).then(mr::pass(0, false))
    .then(mr::settle(0)).then(mr::ciReport(0, "pass")).then(mr::lastDone(0)).then(mr::merge(0))
    .expect(mr::viol.contains("oneRetroPerMerge"))
  run mergeRetroReducedTest = mrr::initPlan(stopped).then(mrr::startTask(0)).then(mrr::acquire(0)).then(mrr::pass(0, false))
    .then(mrr::settle(0)).then(mrr::ciReport(0, "pass")).then(mrr::lastDone(0)).then(mrr::merge(0))
    .expect(mrr::viol.contains("oneRetroPerMerge"))

  run partsDoneTest = pds::initPlan(nested).then(pds::startTask(0)).then(pds::startTask(1)).then(pds::acquire(0))
    .then(pds::stop(0)).then(pds::restart(0)).then(pds::startTask(0)).then(pds::startTask(1)).then(pds::acquire(0))
    .then(pds::subReport(0)).then(pds::ciReport(0, "pass")).then(pds::lastDone(0)).then(pds::reportDefect(0))
    .then(pds::merge(0)).then(pds::pass(0, true)).then(pds::settle(1)).then(pds::acquire(1)).then(pds::pass(1, false))
    .then(pds::settle(1)).then(pds::ciReport(1, "pass")).then(pds::lastDone(1)).expect(not(pds::completion))
  run partsDoneReducedTest = pdsr::initPlan(nested).then(pdsr::startTask(0)).then(pdsr::startTask(1)).then(pdsr::acquire(0))
    .then(pdsr::stop(0)).then(pdsr::restart(0)).then(pdsr::startTask(0)).then(pdsr::startTask(1)).then(pdsr::acquire(0))
    .then(pdsr::subReport(0)).then(pdsr::ciReport(0, "pass")).then(pdsr::lastDone(0)).then(pdsr::reportDefect(0))
    .then(pdsr::merge(0)).then(pdsr::pass(0, true)).then(pdsr::settle(1)).then(pdsr::acquire(1)).then(pdsr::pass(1, false))
    .then(pdsr::settle(1)).then(pdsr::ciReport(1, "pass")).then(pdsr::lastDone(1)).expect(not(pdsr::completion))

  run fixEligibleTest = fe::initPlan(independent).then(fe::startTask(0)).then(fe::acquire(0))
    .then(fe::ciReport(0, "fail")).then(fe::startFix(0)).expect(fe::viol.contains("onlyAllowedStarts"))
  run fixEligibleReducedTest = fer::initPlan(independent).then(fer::startTask(0)).then(fer::acquire(0))
    .then(fer::ciReport(0, "fail")).then(fer::startFix(0)).expect(fer::viol.contains("onlyAllowedStarts"))

  // A fix with no commit, then a second failed result at the same head.
  run fixOnceTest = fo::initPlan(independent).then(fo::startTask(0)).then(fo::acquire(0)).then(fo::pass(0, true))
    .then(fo::settle(0)).then(fo::acquire(1)).then(fo::ciReport(0, "fail")).then(fo::startFix(0)).then(fo::runFix(0))
    .then(fo::endFix(0, false)).then(fo::pass(1, false)).then(fo::afterFix(0)).then(fo::settle(0))
    .then(fo::ciReport(0, "fail")).then(fo::startFix(0)).expect(fo::viol.contains("oneFixPerHead"))
  run fixOnceReducedTest = fonr::initPlan(independent).then(fonr::startTask(0)).then(fonr::acquire(0)).then(fonr::pass(0, true))
    .then(fonr::settle(0)).then(fonr::acquire(1)).then(fonr::ciReport(0, "fail")).then(fonr::startFix(0)).then(fonr::runFix(0))
    .then(fonr::endFix(0, false)).then(fonr::pass(1, false)).then(fonr::afterFix(0)).then(fonr::settle(0))
    .then(fonr::ciReport(0, "fail")).then(fonr::startFix(0)).expect(fonr::viol.contains("oneFixPerHead"))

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
    .then(rs::pass(0, false)).then(rs::settle(0)).then(rs::acquire(1)).then(rs::ciReport(0, "pass"))
    .then(rs::lastDone(0)).then(rs::merge(0)).then(rs::restart(0)).expect(rs::viol.contains("doneStays"))
  run restartStoppedReducedTest = rsr::initPlan(shared).then(rsr::startTask(0)).then(rsr::startTask(1)).then(rsr::acquire(0))
    .then(rsr::pass(0, false)).then(rsr::settle(0)).then(rsr::acquire(1)).then(rsr::ciReport(0, "pass"))
    .then(rsr::lastDone(0)).then(rsr::merge(0)).then(rsr::restart(0)).expect(rsr::viol.contains("doneStays"))

  run closeDoneTest = cd::initPlan(stopped).then(cd::startTask(0)).then(cd::acquire(0)).then(cd::ciReport(0, "pass"))
    .then(cd::close).expect(cd::viol.contains("closeOnlyWhenDone"))
  run closeDoneReducedTest = cdr::initPlan(stopped).then(cdr::startTask(0)).then(cdr::acquire(0)).then(cdr::ciReport(0, "pass"))
    .then(cdr::close).expect(cdr::viol.contains("closeOnlyWhenDone"))

  run closeNoDefectTest = cnd::initPlan(stopped).then(cnd::startTask(0)).then(cnd::acquire(0))
    .then(cnd::pass(0, false)).then(cnd::settle(0)).then(cnd::ciReport(0, "pass")).then(cnd::lastDone(0))
    .then(cnd::reportDefect(0)).then(cnd::merge(0)).then(cnd::close).expect(cnd::viol.contains("closeOnlyWhenDone"))
  run closeNoDefectReducedTest = cndr::initPlan(stopped).then(cndr::startTask(0)).then(cndr::acquire(0))
    .then(cndr::pass(0, false)).then(cndr::settle(0)).then(cndr::ciReport(0, "pass")).then(cndr::lastDone(0))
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

  run lateDefectTest = vl::initPlan(multitarget).then(vl::startTask(0)).then(vl::startTask(1)).then(vl::acquire(0))
    .then(vl::acquire(1)).then(vl::stop(0)).then(vl::restart(0)).then(vl::startTask(0)).then(vl::acquire(0))
    .then(vl::pass(0, true)).then(vl::settle(0)).then(vl::pass(1, true)).then(vl::settle(1)).then(vl::startTask(2))
    .then(vl::acquire(2)).then(vl::pass(2, false)).then(vl::settle(2)).then(vl::tellAttested(0)).then(vl::tellAttested(1))
    .then(vl::takeHead(2)).then(vl::ciReport(0, "pass")).then(vl::lastDone(0)).then(vl::reportDefect(0))
    .then(vl::ciReport(1, "fail")).then(vl::startFix(1)).then(vl::runFix(1)).then(vl::endFix(1, true)).then(vl::afterFix(1))
    .then(vl::confirm(2, 0)).then(vl::acquire(2)).then(vl::reportFailure(2, Set(0, 1), -1)).then(vl::settle(2))
    .then(vl::acquire(1)).then(vl::pass(1, true)).then(vl::settle(1)).then(vl::rejoin(2)).then(vl::acquire(2))
    .then(vl::pass(2, false)).then(vl::settle(2)).then(vl::tellAttested(1)).then(vl::takeHead(2))
    .then(vl::ciReport(1, "pass")).then(vl::lastDone(1)).then(vl::ciReport(2, "pass")).expect(not(vl::completion))
  run lateDefectReducedTest = vlr::initPlan(multitarget).then(vlr::startTask(0)).then(vlr::startTask(1)).then(vlr::acquire(0))
    .then(vlr::acquire(1)).then(vlr::stop(0)).then(vlr::restart(0)).then(vlr::startTask(0)).then(vlr::acquire(0))
    .then(vlr::pass(0, true)).then(vlr::settle(0)).then(vlr::pass(1, true)).then(vlr::settle(1)).then(vlr::startTask(2))
    .then(vlr::acquire(2)).then(vlr::pass(2, false)).then(vlr::settle(2)).then(vlr::tellAttested(0)).then(vlr::tellAttested(1))
    .then(vlr::takeHead(2)).then(vlr::ciReport(0, "pass")).then(vlr::lastDone(0)).then(vlr::reportDefect(0))
    .then(vlr::ciReport(1, "fail")).then(vlr::startFix(1)).then(vlr::runFix(1)).then(vlr::endFix(1, true)).then(vlr::afterFix(1))
    .then(vlr::confirm(2, 0)).then(vlr::acquire(2)).then(vlr::reportFailure(2, Set(0, 1), -1)).then(vlr::settle(2))
    .then(vlr::acquire(1)).then(vlr::pass(1, true)).then(vlr::settle(1)).then(vlr::rejoin(2)).then(vlr::acquire(2))
    .then(vlr::pass(2, false)).then(vlr::settle(2)).then(vlr::tellAttested(1)).then(vlr::takeHead(2))
    .then(vlr::ciReport(1, "pass")).then(vlr::lastDone(1)).then(vlr::ciReport(2, "pass")).expect(not(vlr::completion))

  run serializeJoinedTest = vj::initPlan(serial).then(vj::startTask(0)).then(vj::acquire(0)).then(vj::acquire(1))
    .expect(vj::viol.contains("oneStepPerAgent"))
  run serializeJoinedReducedTest = vjr::initPlan(serial).then(vjr::startTask(0)).then(vjr::acquire(0)).then(vjr::acquire(1))
    .expect(vjr::viol.contains("oneStepPerAgent"))

  // A's fix pushes after U started; T confirms A at the new head, and with no notice
  // U never takes it.
  run notifyHeadTest = vn::initPlan(earlyPlan).then(vn::startTask(0)).then(vn::acquire(0)).then(vn::stop(0))
    .then(vn::restart(0)).then(vn::startTask(0)).then(vn::acquire(0)).then(vn::pass(0, true)).then(vn::settle(0))
    .then(vn::startTask(1)).then(vn::startTask(2)).then(vn::acquire(1)).then(vn::acquire(2))
    .then(vn::ciReport(0, "fail")).then(vn::startFix(0)).then(vn::runFix(0)).then(vn::endFix(0, true))
    .then(vn::afterFix(0)).then(vn::pass(1, false)).then(vn::settle(1)).then(vn::confirm(1, 0)).then(vn::acquire(1))
    .then(vn::pass(1, false)).then(vn::settle(1)).then(vn::pass(2, false)).then(vn::settle(2))
    .then(vn::ciReport(0, "pass")).then(vn::lastDone(0)).then(vn::ciReport(1, "pass")).then(vn::lastDone(1))
    .then(vn::merge(1)).then(vn::reportDefect(1)).then(vn::ciReport(2, "pass")).expect(not(vn::completion))
  run notifyHeadReducedTest = vnr::initPlan(earlyPlan).then(vnr::startTask(0)).then(vnr::acquire(0)).then(vnr::stop(0))
    .then(vnr::restart(0)).then(vnr::startTask(0)).then(vnr::acquire(0)).then(vnr::pass(0, true)).then(vnr::settle(0))
    .then(vnr::startTask(1)).then(vnr::startTask(2)).then(vnr::acquire(1)).then(vnr::acquire(2))
    .then(vnr::ciReport(0, "fail")).then(vnr::startFix(0)).then(vnr::runFix(0)).then(vnr::endFix(0, true))
    .then(vnr::afterFix(0)).then(vnr::pass(1, false)).then(vnr::settle(1)).then(vnr::confirm(1, 0)).then(vnr::acquire(1))
    .then(vnr::pass(1, false)).then(vnr::settle(1)).then(vnr::pass(2, false)).then(vnr::settle(2))
    .then(vnr::ciReport(0, "pass")).then(vnr::lastDone(0)).then(vnr::ciReport(1, "pass")).then(vnr::lastDone(1))
    .then(vnr::merge(1)).then(vnr::reportDefect(1)).then(vnr::ciReport(2, "pass")).expect(not(vnr::completion))

  run adoptHeadTest = va::initPlan(earlyChain).then(va::startTask(0)).then(va::acquire(0)).then(va::pass(0, true))
    .then(va::settle(0)).then(va::startTask(1)).then(va::startTask(2)).then(va::acquire(1)).then(va::acquire(2))
    .then(va::pass(2, false)).then(va::settle(2)).then(va::startTask(3)).then(va::acquire(3))
    .then(va::ciReport(2, "pass")).then(va::lastDone(2)).then(va::pass(3, false)).then(va::settle(3))
    .then(va::ciReport(3, "pass")).then(va::lastDone(3)).then(va::merge(3)).expect(va::viol.contains("attestedMerge"))
  run adoptHeadReducedTest = vahr::initPlan(earlyChain).then(vahr::startTask(0)).then(vahr::acquire(0)).then(vahr::pass(0, true))
    .then(vahr::settle(0)).then(vahr::startTask(1)).then(vahr::startTask(2)).then(vahr::acquire(1)).then(vahr::acquire(2))
    .then(vahr::pass(2, false)).then(vahr::settle(2)).then(vahr::startTask(3)).then(vahr::acquire(3))
    .then(vahr::ciReport(2, "pass")).then(vahr::lastDone(2)).then(vahr::pass(3, false)).then(vahr::settle(3))
    .then(vahr::ciReport(3, "pass")).then(vahr::lastDone(3)).then(vahr::merge(3)).expect(vahr::viol.contains("attestedMerge"))

  run targetsDoneTest = vt::initPlan(afterAttester).then(vt::startTask(0)).then(vt::acquire(0)).then(vt::stop(0))
    .then(vt::restart(0)).then(vt::startTask(0)).then(vt::acquire(0)).then(vt::pass(0, true)).then(vt::settle(0))
    .then(vt::startTask(1)).then(vt::acquire(1)).then(vt::pass(1, false)).then(vt::settle(1)).then(vt::tellAttested(0))
    .then(vt::startTask(2)).then(vt::acquire(2)).then(vt::takeHead(1)).then(vt::ciReport(1, "pass")).then(vt::lastDone(1))
    .then(vt::reportDefect(1)).then(vt::ciReport(0, "fail")).then(vt::startFix(0)).then(vt::runFix(0))
    .then(vt::endFix(0, true)).then(vt::afterFix(0)).then(vt::ciReport(0, "pass")).then(vt::pass(2, false))
    .then(vt::settle(2)).then(vt::ciReport(2, "pass")).expect(not(vt::completion))
  run targetsDoneReducedTest = vtr::initPlan(afterAttester).then(vtr::startTask(0)).then(vtr::acquire(0)).then(vtr::stop(0))
    .then(vtr::restart(0)).then(vtr::startTask(0)).then(vtr::acquire(0)).then(vtr::pass(0, true)).then(vtr::settle(0))
    .then(vtr::startTask(1)).then(vtr::acquire(1)).then(vtr::pass(1, false)).then(vtr::settle(1)).then(vtr::tellAttested(0))
    .then(vtr::startTask(2)).then(vtr::acquire(2)).then(vtr::takeHead(1)).then(vtr::ciReport(1, "pass")).then(vtr::lastDone(1))
    .then(vtr::reportDefect(1)).then(vtr::ciReport(0, "fail")).then(vtr::startFix(0)).then(vtr::runFix(0))
    .then(vtr::endFix(0, true)).then(vtr::afterFix(0)).then(vtr::ciReport(0, "pass")).then(vtr::pass(2, false))
    .then(vtr::settle(2)).then(vtr::ciReport(2, "pass")).expect(not(vtr::completion))

  // Finding 1 (README.md, "Findings"): the failed test before the implementation step returns the task to that
  // later step.
  run returnEarlierTest = ve::initPlan(stale).then(ve::startTask(0)).then(ve::acquire(0))
    .then(ve::reportFailure(0, Set(0), -1)).then(ve::settle(0)).expect(ve::viol.contains("onlyAllowedStarts"))
  run returnEarlierReducedTest = ver::initPlan(stale).then(ver::startTask(0)).then(ver::acquire(0))
    .then(ver::reportFailure(0, Set(0), -1)).then(ver::settle(0)).expect(ver::viol.contains("onlyAllowedStarts"))

  // Finding 2: GitHub refuses the merge, and the second pass of the last step starts a second retro.
  run retroOnceTest = vo::initPlan(independent).then(vo::startTask(0)).then(vo::acquire(0))
    .then(vo::pass(0, true)).then(vo::settle(0)).then(vo::acquire(1)).then(vo::pass(1, false)).then(vo::settle(0))
    .then(vo::tellAttested(0)).then(vo::ciReport(0, "pass")).then(vo::lastDone(0)).then(vo::refuseMerge(0))
    .then(vo::acquire(0)).then(vo::pass(0, true)).then(vo::settle(0)).then(vo::acquire(1)).then(vo::pass(1, false))
    .then(vo::settle(0)).then(vo::tellAttested(0)).then(vo::ciReport(0, "pass")).then(vo::lastDone(0)).then(vo::merge(0))
    .expect(vo::state.retros.get(0) == 2 and vo::viol.contains("oneRetroPerMerge"))
  run retroOnceReducedTest = vor::initPlan(independent).then(vor::startTask(0)).then(vor::acquire(0))
    .then(vor::pass(0, true)).then(vor::settle(0)).then(vor::acquire(1)).then(vor::pass(1, false)).then(vor::settle(0))
    .then(vor::tellAttested(0)).then(vor::ciReport(0, "pass")).then(vor::lastDone(0)).then(vor::refuseMerge(0))
    .then(vor::acquire(0)).then(vor::pass(0, true)).then(vor::settle(0)).then(vor::acquire(1)).then(vor::pass(1, false))
    .then(vor::settle(0)).then(vor::tellAttested(0)).then(vor::ciReport(0, "pass")).then(vor::lastDone(0)).then(vor::merge(0))
    .expect(vor::state.retros.get(0) == 2 and vor::viol.contains("oneRetroPerMerge"))

  // Finding 6: after a failed CI result, the task with no implementation step waits for a CI pass that no step can
  // make, once the owner's stop and later version are spent.
  run ciStopTest = vcs::initPlan(stopped).then(vcs::startTask(0)).then(vcs::acquire(0)).then(vcs::stop(0))
    .then(vcs::restart(0)).then(vcs::startTask(0)).then(vcs::acquire(0)).then(vcs::pass(0, false)).then(vcs::settle(0))
    .then(vcs::ciReport(0, "fail")).then(vcs::ciNotice(0)).expect(not(vcs::completion))
  run ciStopReducedTest = vcsr::initPlan(stopped).then(vcsr::startTask(0)).then(vcsr::acquire(0)).then(vcsr::stop(0))
    .then(vcsr::restart(0)).then(vcsr::startTask(0)).then(vcsr::acquire(0)).then(vcsr::pass(0, false))
    .then(vcsr::settle(0)).then(vcsr::ciReport(0, "fail")).then(vcsr::ciNotice(0)).expect(not(vcsr::completion))

  // Finding 8: variant2's break of onlyAllowedStarts over the family, on plan p6031, by the acts of its counterexample.
  // Task 1's tester runs again on the second implementer's commit (`confirm`), and it and task 0's tester both fail
  // task 1; one settle returns task 1 to its last implementation step, whose earlier tester failed.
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

  // Finding 9: variant3's break of completion over the family, on plan p6031, by the acts of TLC's counterexample,
  // with the CI passes that reduction R1 gave there as CI's reports, and the owner's stop and later version and a
  // defect spent. Task 0's tester fails task 1 while a replay of task 1's tester is open (`confirm`): the return sends
  // task 1 to its last implementation step and leaves the replayed tester Ready in its second group, and once task
  // 1's last step passes again nothing can happen.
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
    .expect(not(vre::completion))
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
    .expect(not(vrec::completion))

  run refuseCycleTest = rc::initPlan(plainCycle).then(rc::stop(0)).then(rc::restart(0)).expect(not(rc::completion))
  run refuseCycleReducedTest = rcr::initPlan(plainCycle).then(rcr::stop(0)).then(rcr::restart(0)).expect(not(rcr::completion))

  run refuseNeedsPartTest = rp::initPlan(needsPart).then(rp::stop(0)).then(rp::restart(0)).expect(not(rp::completion))
  run refuseNeedsPartReducedTest = rpr::initPlan(needsPart).then(rpr::stop(0)).then(rpr::restart(0)).expect(not(rpr::completion))

  run refuseStepsAndOwnerTest = ro::initPlan(ownerAndImplementation).then(ro::startTask(0)).then(ro::stop(0))
    .then(ro::restart(0)).then(ro::startTask(0)).then(ro::subReport(0)).then(ro::ciReport(0, "pass"))
    .expect(not(ro::completion))
  run refuseStepsAndOwnerReducedTest = ror::initPlan(ownerAndImplementation).then(ror::startTask(0)).then(ror::stop(0))
    .then(ror::restart(0)).then(ror::startTask(0)).then(ror::subReport(0)).then(ror::ciReport(0, "pass"))
    .expect(not(ror::completion))

  run refuseUnattestedTest = ru::initPlan(noAttester).then(ru::startTask(0)).then(ru::acquire(0)).then(ru::pass(0, true))
    .then(ru::settle(0)).then(ru::ciReport(0, "pass")).then(ru::lastDone(0)).then(ru::merge(0))
    .expect(Set("attestedDone", "attestedMerge").subseteq(ru::viol))
  run refuseUnattestedReducedTest = rur::initPlan(noAttester).then(rur::startTask(0)).then(rur::acquire(0)).then(rur::pass(0, true))
    .then(rur::settle(0)).then(rur::ciReport(0, "pass")).then(rur::lastDone(0)).then(rur::merge(0))
    .expect(Set("attestedDone", "attestedMerge").subseteq(rur::viol))

  run refuseAttesterKeyedTest = rk::initPlan(bothAuthor).then(rk::startTask(0)).then(rk::acquire(0)).then(rk::stop(0))
    .then(rk::restart(0)).then(rk::startTask(0)).then(rk::acquire(0)).then(rk::pass(0, true)).then(rk::settle(0))
    .then(rk::acquire(1)).then(rk::reportFailure(1, Set(0), -1)).then(rk::settle(0)).then(rk::acquire(0))
    .then(rk::pass(0, true)).then(rk::settle(0)).then(rk::acquire(1)).then(rk::ciReport(0, "pass"))
    .expect(not(rk::completion))
  run refuseAttesterKeyedReducedTest = rkr::initPlan(bothAuthor).then(rkr::startTask(0)).then(rkr::acquire(0)).then(rkr::stop(0))
    .then(rkr::restart(0)).then(rkr::startTask(0)).then(rkr::acquire(0)).then(rkr::pass(0, true)).then(rkr::settle(0))
    .then(rkr::acquire(1)).then(rkr::reportFailure(1, Set(0), -1)).then(rkr::settle(0)).then(rkr::acquire(0))
    .then(rkr::pass(0, true)).then(rkr::settle(0)).then(rkr::acquire(1)).then(rkr::ciReport(0, "pass"))
    .expect(not(rkr::completion))

  run refuseMergeWaitTest = rm::initPlan(refusedMerge).then(rm::startTask(0)).then(rm::acquire(0)).then(rm::stop(0))
    .then(rm::restart(0)).then(rm::startTask(0)).then(rm::acquire(0)).then(rm::pass(0, true)).then(rm::settle(0))
    .then(rm::ciReport(0, "pass")).expect(not(rm::completion))
  run refuseMergeWaitReducedTest = rmr::initPlan(refusedMerge).then(rmr::startTask(0)).then(rmr::acquire(0)).then(rmr::stop(0))
    .then(rmr::restart(0)).then(rmr::startTask(0)).then(rmr::acquire(0)).then(rmr::pass(0, true)).then(rmr::settle(0))
    .then(rmr::ciReport(0, "pass")).expect(not(rmr::completion))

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
    .then(asr::startTask(2)).then(asr::acquire(2)).then(asr::ciReport(1, "pass")).then(asr::lastDone(1))
    .then(asr::pass(2, true)).then(asr::settle(2)).then(asr::acquire(3)).then(asr::pass(3, false)).then(asr::settle(2))
    .then(asr::ciReport(2, "pass")).then(asr::lastDone(2)).then(asr::reportDefect(2)).then(asr::ciReport(0, "pass"))
    .expect(not(asr::completion) and not(asr::didSubReport))
  run disableSubReportReducedTest = asrr::initPlan(nested).then(asrr::startTask(0)).then(asrr::startTask(1)).then(asrr::acquire(0))
    .then(asrr::stop(0)).then(asrr::restart(0)).then(asrr::startTask(0)).then(asrr::startTask(1)).then(asrr::acquire(0))
    .then(asrr::pass(0, true)).then(asrr::settle(1)).then(asrr::acquire(1)).then(asrr::pass(1, false)).then(asrr::settle(1))
    .then(asrr::startTask(2)).then(asrr::acquire(2)).then(asrr::ciReport(1, "pass")).then(asrr::lastDone(1))
    .then(asrr::pass(2, true)).then(asrr::settle(2)).then(asrr::acquire(3)).then(asrr::pass(3, false)).then(asrr::settle(2))
    .then(asrr::ciReport(2, "pass")).then(asrr::lastDone(2)).then(asrr::reportDefect(2)).then(asrr::ciReport(0, "pass"))
    .expect(not(asrr::completion) and not(asrr::didSubReport))

  // On multitarget, the plan of the fixture done-target-restart, the owner stops task 0 with a later version
  // left, and no restart is offered.
  run disableRestartTest = ar::initPlan(multitarget).then(ar::startTask(0)).then(ar::startTask(1))
    .then(ar::acquire(0)).then(ar::acquire(1)).then(ar::stop(0)).expect(not(ar::restartable))
  run disableRestartReducedTest = arr::initPlan(multitarget).then(arr::startTask(0)).then(arr::startTask(1))
    .then(arr::acquire(0)).then(arr::acquire(1)).then(arr::stop(0)).expect(not(arr::restartable))
}
