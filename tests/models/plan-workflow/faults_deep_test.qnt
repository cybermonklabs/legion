// Each planted fault that breaks a property except v-late-defect, fail-records-verdicts and return-shares-rework.
// Those three are tested in faults_test.qnt. The tests here use fixed
// actions under the deeper run's reading of the reduction (deep.qnt: REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED,
// the scope `chains+uncoded`), starting from the fault's fixture of examples.qnt FIXTURES with its own bounds
// and its own `reduce`. gen/faults.test.ts holds each test to the fault catalog of gen/faults.ts.
//
// `deep_fault` binds `workflow.qnt` with deep.qnt's constants (`REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED`,
// `WITNESS_FLAGS = true`, etc.), `DROP = FAULT`, `FOCUS = Set(START)`, and `SETUPS = ONE` holding that one fixture
// alone so `wf::initSetup(ONE[0])` runs the initial state and admission check (`wf::admits`) that deep.qnt runs
// from that fixture, with the fault dropped, without re-checking the other fixtures on every sample.
// `take-offer` has no fixture (`FIXTURE = ""`) and starts from `early`, one of deep.qnt's own setups. Every act
// goes through `act`, which refuses any move that `enabledWork` does not offer under `chains+uncoded`, so a test
// fails whenever a fault's fixture hides its break under the deeper run's reading.
module deep_fault {
  const FAULT: str
  const FIXTURE: str
  import plan_form.REDUCE_CHAINS_UNCODED from "./plan_form"
  import plan_form.Setup from "./plan_form"
  import examples.FIXTURES from "./examples"

  pure val START: str = if (FIXTURE != "") FIXTURE else "early"
  pure val ONE: List[Setup] = FIXTURES.select(r => r.name == START)

  import workflow(PLANS = [], TEXTS = Set("approved"), SETUPS = ONE,
    DROP = FAULT, FOCUS = Set(START), REDUCE = true, REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 0,
    CLEANUPS = 0, MERGE_REFUSALS = 1, STOPS = 0, VERSIONS = 0, DEFECTS = 1, WITNESS_FLAGS = true) as wf from "./workflow"

  action init = wf::initSetup(ONE[0])

  // One helper for every act: refuses any move that `step` (`enabledWork`) does not offer in the current state.
  action act(name: str, a: wf::Args): bool = all {
    wf::enabledWork(wf::state).contains((name, a)),
    if (name == "startTask") wf::startTask(a.id)
    else if (name == "acquire") wf::acquire(a.id)
    else if (name == "pass") wf::doPass(a.id, a.push)
    else if (name == "fail") wf::doReportFailure(a.id, a.targets, a.ret)
    else if (name == "settle") wf::settle(a.id)
    else if (name == "rejoin") wf::rejoin(a.id)
    else if (name == "tellAttested") wf::tellAttested(a.id)
    else if (name == "confirm") wf::confirm(a.id, a.ret)
    else if (name == "takeHead") wf::doTakeHead(a.id)
    else if (name == "lastDone") wf::lastDone(a.id)
    else if (name == "merge") wf::doMerge(a.id)
    else if (name == "refuseMerge") wf::doRefuseMerge(a.id)
    else if (name == "subReport") wf::doSubReport(a.id)
    else if (name == "ciReport") wf::doCiReport(a.id, a.res)
    else if (name == "startFix") wf::startFix(a.id)
    else if (name == "runFix") wf::runFix(a.id)
    else if (name == "endFix") wf::doEndFix(a.id, a.push)
    else if (name == "afterFix") wf::afterFix(a.id)
    else if (name == "ciNotice") wf::ciNotice(a.id)
    else if (name == "stop") wf::doStop(a.id)
    else if (name == "restart") wf::doRestart(a.id)
    else if (name == "proposeVersion") wf::doProposeVersion
    else if (name == "reportDefect") wf::doReportDefect(a.id)
    else if (name == "nextChange") wf::nextChange(a.id)
    else wf::close(a.id)
  }

  action startTask(t) = act("startTask", wf::arg(t))
  action acquire(s) = act("acquire", wf::arg(s))
  action pass(s, push) = act("pass", wf::arg(s).with("push", push))
  action reportFailure(s, targets, ret) = act("fail", wf::arg(s).with("targets", targets).with("ret", ret))
  action settle(t) = act("settle", wf::arg(t))
  action rejoin(t) = act("rejoin", wf::arg(t))
  action tellAttested(t) = act("tellAttested", wf::arg(t))
  action confirm(t, g) = act("confirm", wf::arg(t).with("ret", g))
  action takeHead(t) = act("takeHead", wf::arg(t))
  action lastDone(t) = act("lastDone", wf::arg(t))
  action merge(t) = act("merge", wf::arg(t))
  action refuseMerge(t) = act("refuseMerge", wf::arg(t))
  action subReport(t) = act("subReport", wf::arg(t))
  action ciReport(t, res) = act("ciReport", wf::arg(t).with("res", res))
  action startFix(t) = act("startFix", wf::arg(t))
  action runFix(t) = act("runFix", wf::arg(t))
  action endFix(t, push) = act("endFix", wf::arg(t).with("push", push))
  action afterFix(t) = act("afterFix", wf::arg(t))
  action ciNotice(t) = act("ciNotice", wf::arg(t))
  action stop(t) = act("stop", wf::arg(t))
  action restart(t) = act("restart", wf::arg(t))
  action proposeVersion = act("proposeVersion", wf::arg(-1))
  action reportDefect(t) = act("reportDefect", wf::arg(t))
  action close = act("close", wf::arg(0))
  // Under reduction R1 (`ciPassOnly`), settling a task to `Last` may set its CI pass at once or leave it `"none"`.
  action ciPassed(t) = if (wf::state.ci.get(t) == "pass") all { wf::state' = wf::state, wf::viol' = wf::viol }
    else ciReport(t, "pass")

  val state = wf::state
  val Wait = wf::Wait
  pure def arg(t) = wf::arg(t)
  pure def canStartTask(w, t) = wf::canStartTask(w, t)

  // Forward the properties that the faults break and the witness that action-subReport checks.
  val attestedDone = wf::attestedDone
  val oneStepPerAgent = wf::oneStepPerAgent
  val startOrder = wf::startOrder
  val mergeOrder = wf::mergeOrder
  val doneStays = wf::doneStays
  val oneFixPerHead = wf::oneFixPerHead
  val fixAlone = wf::fixAlone
  val closeOnlyWhenDone = wf::closeOnlyWhenDone
  val restartable = wf::restartable
  val completionOnFixtures = wf::completionOnFixtures
  val onlyAllowedStartsOnFixtures = wf::onlyAllowedStartsOnFixtures
  val oneRetroPerMergeOnFixtures = wf::oneRetroPerMergeOnFixtures
  val attestedMergeOnFixtures = wf::attestedMergeOnFixtures
  val measureDecreases = wf::measureDecreases
  val versionEditable = wf::versionEditable
  val versionOwned = wf::versionOwned
  val versionReferences = wf::versionReferences
  val didSubReport = wf::didSubReport
}

module faults_deep_test {
  // Rules of the approved text that v37 states too.
  import deep_fault(FAULT = "start-needs", FIXTURE = "early") as sn
  import deep_fault(FAULT = "part-parent", FIXTURE = "nested") as pp
  import deep_fault(FAULT = "part-added", FIXTURE = "nested-repair") as pa
  import deep_fault(FAULT = "agent-free", FIXTURE = "shared") as af
  import deep_fault(FAULT = "fix-step-order", FIXTURE = "later-implementation") as fs
  import deep_fault(FAULT = "fix-only-push", FIXTURE = "independent") as fp
  import deep_fault(FAULT = "return-destination", FIXTURE = "default") as rd
  import deep_fault(FAULT = "group-reported", FIXTURE = "default") as gr
  import deep_fault(FAULT = "default-common-head", FIXTURE = "default") as dh
  import deep_fault(FAULT = "preserve-done", FIXTURE = "shared-stops") as pd
  import deep_fault(FAULT = "take-offer", FIXTURE = "") as tk
  import deep_fault(FAULT = "all-attesters", FIXTURE = "after-attester") as aa
  import deep_fault(FAULT = "no-open-fix", FIXTURE = "shared-part") as nf
  import deep_fault(FAULT = "current-ci", FIXTURE = "stopped") as cc
  import deep_fault(FAULT = "separate-merge", FIXTURE = "early-chain") as sm
  import deep_fault(FAULT = "merge-needs", FIXTURE = "early") as mn
  import deep_fault(FAULT = "merge-retro", FIXTURE = "stopped") as mr
  import deep_fault(FAULT = "parts-done", FIXTURE = "nested") as pds
  import deep_fault(FAULT = "fix-eligible", FIXTURE = "independent") as fe
  import deep_fault(FAULT = "fix-once", FIXTURE = "independent") as fo
  import deep_fault(FAULT = "fix-drained", FIXTURE = "independent") as fd
  import deep_fault(FAULT = "restart-stopped", FIXTURE = "shared-versions") as rs
  import deep_fault(FAULT = "close-done", FIXTURE = "stopped") as cd
  import deep_fault(FAULT = "close-no-defect", FIXTURE = "stopped-defect") as cnd

  // Rules of the approved text from the first model (F-A to F-E).
  import deep_fault(FAULT = "v-confirm-stale", FIXTURE = "stale") as vc
  import deep_fault(FAULT = "v-substitute", FIXTURE = "oldinput") as vs
  import deep_fault(FAULT = "v-serialize-joined", FIXTURE = "serial") as vj
  import deep_fault(FAULT = "v-notify-head", FIXTURE = "early-ci-fail") as vn
  import deep_fault(FAULT = "v-adopt-head", FIXTURE = "early-chain-fail") as va
  import deep_fault(FAULT = "v-targets-done", FIXTURE = "after-attester-ci-fail") as vt

  // Rules of the approved text for findings 2, 8 and 9.
  import deep_fault(FAULT = "v2-retro-once", FIXTURE = "retro-refused") as vo
  import deep_fault(FAULT = "v3-return-together", FIXTURE = "returns-together") as vrt
  import deep_fault(FAULT = "v4-return-ends-replay", FIXTURE = "returns-together") as vre

  // Rules of root spec version 40 where the model's variant4 departed from it.
  import deep_fault(FAULT = "add-wait-cycle", FIXTURE = "add-cycle") as awc
  import deep_fault(FAULT = "version-wait-cycle", FIXTURE = "version-cycle") as vwc
  import deep_fault(FAULT = "version-add-wait-cycle", FIXTURE = "version-add-cycle") as vac
  import deep_fault(FAULT = "version-task-editable", FIXTURE = "version-editable") as ved
  import deep_fault(FAULT = "version-task-owner", FIXTURE = "version-owner") as von
  import deep_fault(FAULT = "version-references", FIXTURE = "version-reference") as vrf

  // Refusals and action faults.
  import deep_fault(FAULT = "refuse-needs-part", FIXTURE = "needs-added-part") as rp
  import deep_fault(FAULT = "refuse-steps-and-owner", FIXTURE = "owner-and-implementation") as ro
  import deep_fault(FAULT = "refuse-unattested", FIXTURE = "no-attester") as ru
  import deep_fault(FAULT = "refuse-wait-cycle", FIXTURE = "merge-cycle") as rw
  import deep_fault(FAULT = "action-subReport", FIXTURE = "nested") as asr
  import deep_fault(FAULT = "action-restart", FIXTURE = "done-target-restart") as ar
  import deep_fault(FAULT = "action-owner-ci", FIXTURE = "shared-part") as aoc

  // Rules of the approved text that v37 states too.
  run startNeedsDeepTest = sn::init.then(sn::startTask(1)).expect(not(sn::startOrder))

  run partParentDeepTest = pp::init.then(pp::startTask(1)).expect(not(pp::startOrder))

  run partAddedDeepTest = pa::init.then(pa::startTask(0)).then(pa::startTask(3))
    .expect(not(pa::startOrder))

  run agentFreeDeepTest = af::init.then(af::startTask(0)).then(af::startTask(1))
    .then(af::acquire(0)).then(af::acquire(1)).expect(not(af::oneStepPerAgent))

  run fixStepOrderDeepTest = fs::init.then(fs::startTask(0)).then(fs::acquire(0))
    .then(fs::pass(0, true)).then(fs::settle(0)).then(fs::acquire(1)).then(fs::ciReport(0, "fail"))
    .then(fs::startFix(0)).then(fs::runFix(0)).then(fs::pass(1, false)).then(fs::settle(0))
    .then(fs::acquire(2)).expect(not(fs::onlyAllowedStartsOnFixtures))

  run fixOnlyPushDeepTest = fp::init.then(fp::startTask(0)).then(fp::acquire(0))
    .then(fp::pass(0, true)).then(fp::settle(0)).then(fp::acquire(1)).then(fp::ciReport(0, "fail"))
    .then(fp::startFix(0)).then(fp::runFix(0)).then(fp::pass(1, true)).expect(not(fp::fixAlone))

  run returnDestinationDeepTest = rd::init.then(rd::startTask(0)).then(rd::acquire(0))
    .then(rd::reportFailure(0, Set(), 3)).then(rd::settle(0))
    .expect(not(rd::onlyAllowedStartsOnFixtures))

  run groupReportedDeepTest = gr::init.then(gr::startTask(0)).then(gr::settle(0))
    .expect(not(gr::onlyAllowedStartsOnFixtures))

  run defaultCommonHeadDeepTest = dh::init.then(dh::startTask(0)).then(dh::acquire(0))
    .then(dh::pass(0, false)).then(dh::settle(0)).then(dh::acquire(1)).then(dh::pass(1, true))
    .then(dh::settle(0)).then(dh::acquire(2)).then(dh::acquire(3)).then(dh::pass(2, true))
    .then(dh::pass(3, false)).then(dh::settle(0)).expect(not(dh::onlyAllowedStartsOnFixtures))

  run preserveDoneDeepTest = pd::init.then(pd::startTask(0)).then(pd::startTask(1))
    .then(pd::acquire(0)).then(pd::pass(0, false)).then(pd::settle(0)).then(pd::acquire(1))
    .then(pd::ciPassed(0)).then(pd::lastDone(0)).then(pd::merge(0)).then(pd::stop(0))
    .expect(not(pd::doneStays))

  // No fixture: runs from `early`, one setup of deep.qnt.
  run takeOfferDeepTest = tk::init.then(tk::startTask(0)).then(tk::acquire(0)).then(tk::takeHead(0))
    .expect(not(tk::measureDecreases))

  run allAttestersDeepTest = aa::init.then(aa::startTask(0)).then(aa::acquire(0))
    .then(aa::pass(0, true)).then(aa::settle(0)).then(aa::startTask(1)).then(aa::ciPassed(0))
    .then(aa::lastDone(0)).expect(not(aa::attestedDone))

  run noOpenFixDeepTest = nf::init.then(nf::startTask(0)).then(nf::startTask(1))
    .then(nf::startTask(2)).then(nf::acquire(0)).then(nf::pass(0, true)).then(nf::settle(1))
    .then(nf::acquire(1)).then(nf::acquire(2)).then(nf::ciReport(1, "fail")).then(nf::startFix(1))
    .then(nf::pass(1, true)).then(nf::settle(1)).then(nf::ciReport(1, "pass")).then(nf::lastDone(1))
    .then(nf::pass(2, false)).then(nf::runFix(1)).then(nf::endFix(1, true)).then(nf::afterFix(1))
    .expect(not(nf::doneStays))

  run currentCiDeepTest = cc::init.then(cc::startTask(0)).then(cc::acquire(0))
    .then(cc::pass(0, false)).then(cc::settle(0)).then(cc::lastDone(0)).then(cc::merge(0))
    .expect(not(cc::completionOnFixtures))

  run separateMergeDeepTest = sm::init.then(sm::startTask(0)).then(sm::acquire(0))
    .then(sm::pass(0, true)).then(sm::settle(0)).then(sm::startTask(1)).then(sm::startTask(2))
    .then(sm::acquire(1)).then(sm::acquire(2)).then(sm::pass(1, false)).then(sm::settle(1)).then(sm::tellAttested(0))
    .then(sm::ciPassed(0)).then(sm::lastDone(0)).then(sm::merge(0)).expect(not(sm::mergeOrder))

  // Task 2, which needs task 0 and attests nothing, merges while task 0 is not done (as in faults_test.qnt).
  run mergeNeedsDeepTest = mn::init.then(mn::startTask(0)).then(mn::acquire(0))
    .then(mn::pass(0, true)).then(mn::settle(0)).then(mn::startTask(1)).then(mn::startTask(2))
    .then(mn::acquire(1)).then(mn::acquire(2)).then(mn::pass(1, false)).then(mn::settle(1)).then(mn::tellAttested(0))
    .then(mn::pass(2, false)).then(mn::settle(2)).then(mn::ciPassed(2)).then(mn::lastDone(2)).then(mn::merge(2))
    .expect(not(mn::mergeOrder))

  run mergeRetroDeepTest = mr::init.then(mr::startTask(0)).then(mr::acquire(0))
    .then(mr::pass(0, false)).then(mr::settle(0)).then(mr::ciReport(0, "pass"))
    .then(mr::lastDone(0)).then(mr::merge(0)).expect(not(mr::oneRetroPerMergeOnFixtures))

  run partsDoneDeepTest = pds::init.then(pds::startTask(0)).then(pds::startTask(1))
    .then(pds::subReport(0)).then(pds::ciPassed(0)).then(pds::lastDone(0)).then(pds::merge(0))
    .then(pds::acquire(0)).then(pds::pass(0, true)).then(pds::settle(1)).then(pds::acquire(1))
    .then(pds::pass(1, false)).then(pds::settle(1)).then(pds::tellAttested(1)).then(pds::ciPassed(1)).then(pds::lastDone(1))
    .expect(not(pds::completionOnFixtures))

  run fixEligibleDeepTest = fe::init.then(fe::startTask(0)).then(fe::acquire(0))
    .then(fe::ciReport(0, "fail")).then(fe::startFix(0))
    .expect(not(fe::onlyAllowedStartsOnFixtures))

  run fixOnceDeepTest = fo::init.then(fo::startTask(0)).then(fo::acquire(0))
    .then(fo::pass(0, true)).then(fo::settle(0)).then(fo::acquire(1)).then(fo::ciReport(0, "fail"))
    .then(fo::startFix(0)).then(fo::runFix(0)).then(fo::endFix(0, false)).then(fo::pass(1, false))
    .then(fo::afterFix(0)).then(fo::settle(0)).then(fo::tellAttested(0)).then(fo::ciReport(0, "fail")).then(fo::startFix(0))
    .expect(not(fo::oneFixPerHead))

  run fixDrainedDeepTest = fd::init.then(fd::startTask(0)).then(fd::acquire(0))
    .then(fd::pass(0, true)).then(fd::settle(0)).then(fd::acquire(1)).then(fd::ciReport(0, "fail"))
    .then(fd::startFix(0)).then(fd::runFix(0)).then(fd::endFix(0, true)).then(fd::afterFix(0))
    .expect(not(fd::onlyAllowedStartsOnFixtures))

  run restartStoppedDeepTest = rs::init.then(rs::startTask(0)).then(rs::startTask(1))
    .then(rs::acquire(0)).then(rs::pass(0, false)).then(rs::settle(0)).then(rs::acquire(1))
    .then(rs::ciPassed(0)).then(rs::lastDone(0)).then(rs::merge(0)).then(rs::restart(0))
    .expect(not(rs::doneStays))

  run closeDoneDeepTest = cd::init.then(cd::startTask(0)).then(cd::acquire(0))
    .then(cd::ciReport(0, "pass")).then(cd::close).expect(not(cd::closeOnlyWhenDone))

  run closeNoDefectDeepTest = cnd::init.then(cnd::startTask(0)).then(cnd::acquire(0))
    .then(cnd::pass(0, false)).then(cnd::settle(0)).then(cnd::ciPassed(0))
    .then(cnd::lastDone(0)).then(cnd::reportDefect(0)).then(cnd::merge(0)).then(cnd::close)
    .expect(not(cnd::closeOnlyWhenDone))

  // Rules of the approved text from the first model (F-A to F-E).
  run vConfirmStaleDeepTest = vc::init.then(vc::startTask(0)).then(vc::acquire(0))
    .then(vc::pass(0, false)).then(vc::settle(0)).then(vc::tellAttested(0)).then(vc::acquire(1))
    .then(vc::pass(1, true)).then(vc::settle(0)).then(vc::ciPassed(0))
    .expect(not(vc::completionOnFixtures))

  run vSubstituteDeepTest = vs::init.then(vs::startTask(0)).then(vs::acquire(0))
    .then(vs::pass(0, true)).then(vs::settle(0)).then(vs::acquire(1)).then(vs::pass(1, false))
    .then(vs::settle(0)).then(vs::tellAttested(0)).then(vs::startTask(1)).then(vs::ciPassed(0))
    .then(vs::lastDone(0)).then(vs::acquire(2)).then(vs::pass(2, true)).then(vs::settle(1))
    .then(vs::acquire(3)).then(vs::reportFailure(3, Set(1), -1)).then(vs::settle(1))
    .then(vs::acquire(2)).then(vs::pass(2, true)).then(vs::settle(1)).then(vs::acquire(3))
    .then(vs::ciReport(1, "pass")).expect(not(vs::completionOnFixtures))

  run vSerializeJoinedDeepTest = vj::init.then(vj::startTask(0)).then(vj::acquire(0))
    .then(vj::acquire(1)).expect(not(vj::oneStepPerAgent))

  // Task 2's last step starts its merger (merger-at-attested), and with no notice of task 0's new head its merger
  // never takes it.
  run vNotifyHeadDeepTest = vn::init.then(vn::startTask(0)).then(vn::acquire(0))
    .then(vn::pass(0, true)).then(vn::settle(0)).then(vn::startTask(1)).then(vn::startTask(2))
    .then(vn::acquire(1)).then(vn::acquire(2)).then(vn::ciReport(0, "fail")).then(vn::startFix(0))
    .then(vn::runFix(0)).then(vn::endFix(0, true)).then(vn::afterFix(0)).then(vn::pass(1, false))
    .then(vn::settle(1)).then(vn::confirm(1, 0)).then(vn::acquire(1)).then(vn::pass(1, false))
    .then(vn::settle(1)).then(vn::pass(2, false)).then(vn::settle(2)).then(vn::ciReport(0, "pass"))
    .then(vn::lastDone(0)).then(vn::ciPassed(1)).then(vn::lastDone(1)).then(vn::merge(1))
    .then(vn::ciPassed(2)).then(vn::lastDone(2)).expect(not(vn::completionOnFixtures))

  run vAdoptHeadDeepTest = va::init.then(va::startTask(0)).then(va::acquire(0))
    .then(va::pass(0, true)).then(va::settle(0)).then(va::startTask(1)).then(va::startTask(2))
    .then(va::acquire(2)).then(va::pass(2, false)).then(va::settle(2)).then(va::startTask(3))
    .then(va::ciPassed(2)).then(va::lastDone(2)).then(va::acquire(3)).then(va::pass(3, false))
    .then(va::settle(3)).then(va::ciPassed(3)).then(va::lastDone(3)).then(va::merge(3))
    .expect(not(va::attestedMergeOnFixtures))

  // Task 2's last step starts its merger (merger-at-attested), and it waits there for task 0's attestation, which
  // the done tester never gives.
  run vTargetsDoneDeepTest = vt::init.then(vt::startTask(0)).then(vt::acquire(0))
    .then(vt::pass(0, true)).then(vt::settle(0)).then(vt::startTask(1)).then(vt::acquire(1))
    .then(vt::pass(1, false)).then(vt::settle(1)).then(vt::tellAttested(0)).then(vt::startTask(2))
    .then(vt::acquire(2)).then(vt::takeHead(1)).then(vt::ciPassed(1)).then(vt::lastDone(1))
    .then(vt::ciReport(0, "fail")).then(vt::startFix(0)).then(vt::runFix(0))
    .then(vt::endFix(0, true)).then(vt::afterFix(0)).then(vt::ciReport(0, "pass"))
    .then(vt::pass(2, false)).then(vt::settle(2)).then(vt::ciPassed(2)).then(vt::lastDone(2))
    .expect(not(vt::completionOnFixtures))

  // Rules of the approved text for findings 2, 8 and 9. Finding 6's rule v2-ci-stop breaks no property since the
  // told owner can run the job again (action-owner-ci, gen/faults.ts).
  run v2RetroOnceDeepTest = vo::init.then(vo::startTask(0)).then(vo::acquire(0))
    .then(vo::pass(0, true)).then(vo::settle(0)).then(vo::acquire(1)).then(vo::pass(1, false))
    .then(vo::settle(0)).then(vo::tellAttested(0)).then(vo::ciPassed(0)).then(vo::lastDone(0))
    .then(vo::refuseMerge(0)).then(vo::acquire(0)).then(vo::pass(0, true)).then(vo::settle(0))
    .then(vo::acquire(1)).then(vo::pass(1, false)).then(vo::settle(0)).then(vo::tellAttested(0))
    .then(vo::ciPassed(0)).then(vo::lastDone(0)).then(vo::merge(0))
    .expect(not(vo::oneRetroPerMergeOnFixtures))

  // v3-return-together: the acts of finding 8's counterexample on plan p6031, under the reduction it was found in
  // (README.md, "Findings").
  run v3ReturnTogetherDeepTest = vrt::init.then(vrt::startTask(2)).then(vrt::startTask(1))
    .then(vrt::acquire(4)).then(vrt::acquire(1)).then(vrt::pass(4, false)).then(vrt::settle(2))
    .then(vrt::ciPassed(2)).then(vrt::lastDone(2)).then(vrt::pass(1, true)).then(vrt::settle(1))
    .then(vrt::acquire(2)).then(vrt::pass(2, false)).then(vrt::settle(1)).then(vrt::acquire(3))
    .then(vrt::reportFailure(3, Set(), 1)).then(vrt::settle(1)).then(vrt::acquire(2)).then(vrt::pass(2, false))
    .then(vrt::settle(1)).then(vrt::acquire(3)).then(vrt::pass(3, true)).then(vrt::settle(1))
    .then(vrt::startTask(0)).then(vrt::confirm(1, 1)).then(vrt::acquire(0)).then(vrt::reportFailure(0, Set(1), -1))
    .then(vrt::acquire(2)).then(vrt::reportFailure(2, Set(1), -1)).then(vrt::settle(0))
    .expect(not(vrt::onlyAllowedStartsOnFixtures))

  // v4-return-ends-replay: the acts of TLC's 41-state counterexample of completion on plan p6031 without the rule,
  // under the reduction it was found in (finding 9, README.md, "Findings"), with the CI passes that reduction R1
  // gave. Task 1's tester runs again on the second implementer's commit (`confirm`), and task 0's tester, which read
  // the old head, fails task 1 while that replay is open: with the rule dropped, the return leaves the replayed tester
  // Ready in task 1's second group, and once task 1's last step passes again nothing can happen but the start of
  // task 0's merger (merger-at-attested).
  run v4ReturnEndsReplayDeepTest = vre::init.then(vre::startTask(1)).then(vre::startTask(2))
    .then(vre::acquire(1)).then(vre::acquire(4)).then(vre::pass(1, true)).then(vre::settle(1))
    .then(vre::pass(4, false)).then(vre::settle(2)).then(vre::ciPassed(2)).then(vre::acquire(2))
    .then(vre::lastDone(2)).then(vre::pass(2, false)).then(vre::settle(1)).then(vre::acquire(3))
    .then(vre::pass(3, true)).then(vre::settle(1)).then(vre::startTask(0)).then(vre::confirm(1, 1))
    .then(vre::acquire(2)).then(vre::reportFailure(2, Set(1), -1)).then(vre::settle(1)).then(vre::acquire(1))
    .then(vre::pass(1, true)).then(vre::settle(1)).then(vre::acquire(2)).then(vre::pass(2, false))
    .then(vre::settle(1)).then(vre::acquire(3)).then(vre::acquire(0)).then(vre::pass(3, true)).then(vre::settle(1))
    .then(vre::confirm(1, 1)).then(vre::reportFailure(0, Set(1), -1)).then(vre::settle(0)).then(vre::acquire(3))
    .then(vre::pass(3, true)).then(vre::settle(1)).then(vre::rejoin(0)).then(vre::ciPassed(1)).then(vre::acquire(0))
    .then(vre::pass(0, false)).then(vre::settle(0)).then(vre::ciPassed(0)).then(vre::lastDone(0))
    .expect(not(vre::completionOnFixtures))

  // Rules of root spec version 40 where the model's variant4 departed from it.
  // add-wait-cycle: GitHub refuses task 0's merge, and with the rule dropped its sub-owner adds part 2, whose parts'
  // waits form a cycle: tasks 3 and 4 pass their last steps, and neither 5 nor 6 can start.
  run addWaitCycleDeepTest = awc::init.then(awc::startTask(0)).then(awc::startTask(1)).then(awc::acquire(0))
    .then(awc::pass(0, true)).then(awc::settle(1)).then(awc::acquire(1)).then(awc::pass(1, false)).then(awc::settle(1))
    .then(awc::tellAttested(1)).then(awc::ciPassed(1)).then(awc::lastDone(1)).then(awc::subReport(0))
    .then(awc::ciPassed(0)).then(awc::lastDone(0)).then(awc::refuseMerge(0)).then(awc::startTask(2))
    .then(awc::startTask(3)).then(awc::startTask(4)).then(awc::acquire(2)).then(awc::acquire(3))
    .then(awc::pass(2, true)).then(awc::settle(3)).then(awc::pass(3, true)).then(awc::settle(4))
    .then(awc::ciPassed(3)).then(awc::ciPassed(4)).then(awc::ciPassed(2))
    .expect(not(awc::completionOnFixtures))

  // Refusals and action faults.
  // Task 3 needs the added part 2, which no return adds: part 1 runs, task 0 merges, and task 3 never starts.
  run refuseNeedsPartDeepTest = rp::init.then(rp::startTask(0)).then(rp::startTask(1)).then(rp::acquire(0))
    .then(rp::pass(0, true)).then(rp::settle(1)).then(rp::acquire(1)).then(rp::pass(1, false)).then(rp::settle(1))
    .then(rp::tellAttested(1)).then(rp::ciPassed(1)).then(rp::lastDone(1)).then(rp::subReport(0))
    .then(rp::ciPassed(0)).then(rp::lastDone(0)).then(rp::merge(0))
    .then(rp::act("close", rp::arg(-2)))
    .expect(rp::state.closed.contains(-2) and rp::state.phase.get(3) == rp::Wait and
      not(rp::canStartTask(rp::state, 3)) and not(rp::state.closed.contains(0)))
    .expect(not(rp::completionOnFixtures))

  run refuseStepsAndOwnerDeepTest = ro::init.then(ro::startTask(0)).then(ro::subReport(0))
    .then(ro::ciPassed(0)).expect(not(ro::completionOnFixtures))

  run refuseUnattestedDeepTest = ru::init.then(ru::startTask(0)).then(ru::acquire(0))
    .then(ru::pass(0, true)).then(ru::settle(0)).then(ru::ciPassed(0)).then(ru::lastDone(0))
    .then(ru::merge(0)).expect(not(ru::attestedDone))

  run refuseWaitCycleDeepTest = rw::init.then(rw::startTask(0)).then(rw::startTask(1))
    .then(rw::acquire(0)).then(rw::acquire(1)).then(rw::pass(0, true)).then(rw::settle(0))
    .then(rw::pass(1, true)).then(rw::settle(1)).then(rw::ciPassed(0)).then(rw::ciPassed(1))
    .expect(not(rw::completionOnFixtures))

  run actionSubReportDeepTest = asr::init.then(asr::startTask(0)).then(asr::startTask(1))
    .then(asr::acquire(0)).then(asr::pass(0, true)).then(asr::settle(1)).then(asr::acquire(1))
    .then(asr::pass(1, false)).then(asr::settle(1)).then(asr::tellAttested(1)).then(asr::startTask(2)).then(asr::ciPassed(1))
    .then(asr::lastDone(1)).then(asr::acquire(2)).then(asr::pass(2, true)).then(asr::settle(2))
    .then(asr::acquire(3)).then(asr::pass(3, false)).then(asr::settle(2)).then(asr::tellAttested(2)).then(asr::ciPassed(2))
    .then(asr::lastDone(2)).then(asr::ciReport(0, "pass"))
    .expect(not(asr::completionOnFixtures) and not(asr::didSubReport))

  run actionRestartDeepTest = ar::init.then(ar::startTask(0)).then(ar::startTask(1)).then(ar::stop(0))
    .expect(not(ar::restartable))

  // action-owner-ci: the acts of the trace of completion on the fixture shared-part (workflow_test.qnt,
  // sharedPartTold). Part 1's implementer pushes, CI fails, a fix starts and ends with no commit, CI fails again at
  // the same head, no second fix starts and Legion tells the owner; with the owner's acts taken out, part 1 waits at
  // its last step and nothing can happen.
  run actionOwnerCiDeepTest = aoc::init.then(aoc::startTask(0)).then(aoc::startTask(2)).then(aoc::acquire(2))
    .then(aoc::ciReport(0, "pass")).then(aoc::ciReport(2, "pass")).then(aoc::startTask(1)).then(aoc::pass(2, false))
    .then(aoc::settle(2)).then(aoc::lastDone(2)).then(aoc::acquire(0)).then(aoc::ciReport(1, "pass"))
    .then(aoc::pass(0, true)).then(aoc::ciReport(1, "fail")).then(aoc::settle(1)).then(aoc::acquire(1))
    .then(aoc::startFix(1)).then(aoc::pass(1, false)).then(aoc::settle(1)).then(aoc::runFix(1))
    .then(aoc::endFix(1, false)).then(aoc::ciReport(1, "fail")).then(aoc::afterFix(1)).then(aoc::tellAttested(1))
    .then(aoc::ciNotice(1)).expect(not(aoc::completionOnFixtures))

  // The earlier plan and its first version run before a second version introduces the cycle. Every act is offered
  // under chains+uncoded; dropping only this delivery-time refusal leaves both merges waiting for an attester.
  run versionWaitCycleDeepTest = vwc::init.then(vwc::startTask(0)).then(vwc::startTask(1))
    .then(vwc::acquire(0)).then(vwc::acquire(1)).then(vwc::proposeVersion)
    .then(vwc::pass(0, true)).then(vwc::settle(0)).then(vwc::ciPassed(0)).then(vwc::proposeVersion)
    .then(vwc::pass(1, true)).then(vwc::settle(1)).then(vwc::ciPassed(1))
    .expect(not(vwc::completionOnFixtures))

  run versionAddedCycleDeepTest = vac::init.then(vac::startTask(0)).then(vac::startTask(1))
    .then(vac::acquire(0)).then(vac::acquire(1)).then(vac::pass(0, true)).then(vac::settle(0))
    .then(vac::ciPassed(0)).then(vac::proposeVersion).then(vac::pass(1, true)).then(vac::settle(1))
    .then(vac::startTask(3)).then(vac::acquire(3)).then(vac::ciPassed(1))
    .then(vac::pass(3, false)).then(vac::settle(3)).then(vac::lastDone(3)).then(vac::ciPassed(3))
    .expect(not(vac::completionOnFixtures))
  run versionEditableDeepTest = ved::init.then(ved::startTask(0)).then(ved::startTask(1))
    .then(ved::acquire(0)).then(ved::proposeVersion).expect(not(ved::versionEditable))
  run versionOwnedDeepTest = von::init.then(von::startTask(0)).then(von::acquire(0))
    .then(von::proposeVersion).expect(not(von::versionOwned))
  run versionReferencesDeepTest = vrf::init.then(vrf::startTask(2)).then(vrf::acquire(2))
    .then(vrf::proposeVersion).expect(not(vrf::versionReferences))
}
