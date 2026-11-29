module faults_test {
  import examples.* from "./examples"
  import fault_basis(POLICY = "approved", FAULT = "start-needs") as sn from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "part-parent") as pp from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "part-added") as pa from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "agent-free") as af from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "fix-step-order") as fs from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "fix-only-push") as fp from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "own-pass") as op from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "return-destination") as rd from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "group-reported") as gr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "default-common-head") as dh from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "preserve-done") as pd from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "rejoin-repaired") as rr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "all-attesters") as aa from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "early-inputs") as ei from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "no-open-fix") as nf from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "current-ci") as cc from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "separate-merge") as sm from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "merge-needs") as mn from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "merge-retro") as mr from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "parts-done") as pds from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "fix-eligible") as fe from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "fix-drained") as fd from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "restart-stopped") as rs from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "close-done") as cd from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "close-no-defect") as cnd from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-confirm-stale") as vc from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-substitute") as vs from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-late-defect") as vl from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-serialize-joined") as vj from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-notify-head") as vn from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-adopt-head") as va from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "v-targets-done") as vt from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-cycle") as rc from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-needs-part") as rp from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-steps-and-owner") as ro from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-unattested") as ru from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-attester-keyed") as rk from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "refuse-merge-wait") as rm from "./faults"
  import fault_basis(POLICY = "variant", FAULT = "refuse-wait-cycle") as rw from "./faults"
  import fault_basis(POLICY = "approved", FAULT = "action-subReport") as asr from "./faults"

  run startNeedsTest = sn::initPlan(earlyPlan).then(sn::startTask(1)).expect(sn::viol.contains("startOrder"))
  run partParentTest = pp::initPlan(nested).then(pp::startTask(1)).expect(pp::viol.contains("startOrder"))
  run partAddedTest = pa::initPlan(nestedRepair).then(pa::startTask(0)).then(pa::startTask(3))
    .expect(pa::viol.contains("startOrder"))
  run agentFreeTest = af::initPlan(shared).then(af::startTask(0)).then(af::startTask(1))
    .then(af::acquire(0)).then(af::acquire(1)).expect(af::viol.contains("oneStepPerAgent"))
  run fixStepOrderTest = fs::initPlan(independent).then(fs::startTask(0)).then(fs::acquire(0))
    .then(fs::pass(0, true)).then(fs::settle(0)).then(fs::ciReport(0, "fail")).then(fs::startFix(0))
    .then(fs::runFix(0)).then(fs::endFix(0, true)).then(fs::acquire(1))
    .expect(fs::viol.contains("onlyAllowedStarts"))
  run fixOnlyPushTest = fp::initPlan(independent).then(fp::startTask(0)).then(fp::acquire(0))
    .then(fp::pass(0, true)).then(fp::settle(0)).then(fp::ciReport(0, "fail")).then(fp::startFix(0))
    .then(fp::runFix(0)).then(fp::acquire(1)).then(fp::pass(1, true)).expect(fp::viol.contains("fixAlone"))
  run ownPassTest = op::initPlan(ineligible).then(op::startTask(0)).then(op::acquire(0))
    .then(op::pass(0, true)).then(op::settle(0)).then(op::acquire(1)).then(op::pass(1, false))
    .expect(op::viol.contains("noOwnPass"))
  run returnDestinationTest = rd::initPlan(defaultPlan).then(rd::startTask(0)).then(rd::acquire(0))
    .then(rd::reportFailure(0, Set(), 3)).then(rd::settle(0)).expect(rd::viol.contains("onlyAllowedStarts"))
  run groupReportedTest = gr::initPlan(defaultPlan).then(gr::startTask(0)).then(gr::settle(0))
    .expect(gr::viol.contains("onlyAllowedStarts"))
  run defaultCommonHeadTest = dh::initPlan(defaultPlan).then(dh::startTask(0)).then(dh::acquire(0))
    .then(dh::pass(0, false)).then(dh::settle(0)).then(dh::acquire(1)).then(dh::pass(1, true))
    .then(dh::settle(0)).then(dh::acquire(2)).then(dh::pass(2, true)).then(dh::acquire(3)).then(dh::pass(3, false))
    .then(dh::settle(0)).expect(dh::viol.contains("onlyAllowedStarts"))
  run preserveDoneTest = pd::initPlan(stopped).then(pd::startTask(0)).then(pd::acquire(0))
    .then(pd::pass(0, false)).then(pd::settle(0)).then(pd::ciReport(0, "pass"))
    .then(pd::lastDone(0)).then(pd::merge(0)).then(pd::stop(0)).expect(pd::viol.contains("doneStays"))
  run prematureRejoinTest = rr::initPlan(lateReturn).then(rr::stop(0)).then(rr::restart(0)).then(rr::startTask(0))
    .then(rr::acquire(0)).then(rr::pass(0, true)).then(rr::settle(0)).then(rr::startTask(1))
    .then(rr::acquire(1)).then(rr::reportFailure(1, Set(0), -1)).then(rr::settle(1)).then(rr::rejoin(1))
    .then(rr::acquire(1)).then(rr::pass(1, false)).then(rr::settle(1))
    .then(rr::acquire(0)).then(rr::pass(0, true)).then(rr::settle(0))
    .then(rr::acquire(2)).then(rr::pass(2, false)).then(rr::settle(1)).then(rr::ciReport(1, "pass"))
    .then(rr::ciReport(0, "pass")).expect(rr::viol.contains("completion"))
  run allAttestersTest = aa::initPlan(afterAttester).then(aa::startTask(0)).then(aa::acquire(0))
    .then(aa::pass(0, true)).then(aa::settle(0)).then(aa::ciReport(0, "pass"))
    .then(aa::lastDone(0)).expect(aa::viol.contains("attestedDone"))
  run earlyInputsTest = ei::initPlan(earlyChain).then(ei::startTask(0)).then(ei::acquire(0)).then(ei::pass(0, true))
    .then(ei::settle(0)).then(ei::startTask(2)).then(ei::acquire(2)).then(ei::pass(2, false)).then(ei::settle(2))
    .then(ei::ciReport(2, "pass")).then(ei::lastDone(2)).then(ei::startTask(3)).then(ei::acquire(3))
    .then(ei::pass(3, false)).then(ei::settle(3)).then(ei::ciReport(3, "pass")).then(ei::lastDone(3))
    .then(ei::merge(3)).expect(ei::viol.contains("attestedMerge"))
  run noOpenFixTest = nf::initPlan(independent).then(nf::startTask(0)).then(nf::acquire(0))
    .then(nf::pass(0, true)).then(nf::settle(0)).then(nf::ciReport(0, "fail")).then(nf::startFix(0))
    .then(nf::acquire(1)).then(nf::pass(1, true)).then(nf::settle(0)).then(nf::ciReport(0, "pass"))
    .then(nf::lastDone(0)).then(nf::merge(0)).then(nf::runFix(0)).then(nf::endFix(0, true)).then(nf::afterFix(0))
    .expect(nf::viol.contains("doneStays"))
  run currentCiTest = cc::initPlan(stopped).then(cc::stop(0)).then(cc::restart(0)).then(cc::startTask(0))
    .then(cc::acquire(0)).then(cc::pass(0, false)).then(cc::settle(0)).then(cc::lastDone(0))
    .then(cc::reportDefect(0)).then(cc::merge(0)).then(cc::nextChange).expect(cc::viol.contains("completion"))
  run separateMergeTest = sm::initPlan(earlyChain).then(sm::startTask(0)).then(sm::acquire(0)).then(sm::pass(0, true))
    .then(sm::settle(0)).then(sm::startTask(1)).then(sm::acquire(1)).then(sm::pass(1, false)).then(sm::settle(1))
    .then(sm::ciReport(0, "pass")).then(sm::lastDone(0)).then(sm::merge(0)).expect(sm::viol.contains("mergeOrder"))
  run mergeNeedsTest = mn::initPlan(earlyPlan).then(mn::startTask(0)).then(mn::acquire(0)).then(mn::pass(0, true))
    .then(mn::settle(0)).then(mn::startTask(1)).then(mn::acquire(1)).then(mn::pass(1, false)).then(mn::settle(1))
    .then(mn::ciReport(1, "pass")).then(mn::lastDone(1)).then(mn::merge(1)).expect(mn::viol.contains("mergeOrder"))
  run mergeRetroTest = mr::initPlan(stopped).then(mr::startTask(0)).then(mr::acquire(0)).then(mr::pass(0, false))
    .then(mr::settle(0)).then(mr::ciReport(0, "pass")).then(mr::lastDone(0)).then(mr::merge(0))
    .expect(mr::viol.contains("oneRetroPerMerge"))
  run partsDoneTest = pds::initPlan(nested).then(pds::stop(0)).then(pds::restart(0)).then(pds::startTask(0))
    .then(pds::subReport(0)).then(pds::ciReport(0, "pass")).then(pds::lastDone(0))
    .then(pds::reportDefect(0)).then(pds::merge(0)).expect(pds::viol.contains("completion"))
  run fixEligibleTest = fe::initPlan(independent).then(fe::startTask(0)).then(fe::ciReport(0, "fail"))
    .then(fe::startFix(0)).expect(fe::viol.contains("onlyAllowedStarts"))
  run fixDrainedTest = fd::initPlan(independent).then(fd::startTask(0)).then(fd::acquire(0))
    .then(fd::pass(0, true)).then(fd::settle(0)).then(fd::ciReport(0, "fail")).then(fd::startFix(0))
    .then(fd::runFix(0)).then(fd::acquire(1)).then(fd::endFix(0, true)).then(fd::afterFix(0))
    .expect(fd::viol.contains("onlyAllowedStarts"))
  run restartStoppedTest = rs::initPlan(stopped).then(rs::startTask(0)).then(rs::acquire(0))
    .then(rs::pass(0, false)).then(rs::settle(0)).then(rs::ciReport(0, "pass")).then(rs::lastDone(0))
    .then(rs::merge(0)).then(rs::restart(0)).expect(rs::viol.contains("doneStays"))
  run closeDoneTest = cd::initPlan(stopped).then(cd::startTask(0)).then(cd::ciReport(0, "pass"))
    .then(cd::close).expect(cd::viol.contains("closeOnlyWhenDone"))
  run closeNoDefectTest = cnd::initPlan(stopped).then(cnd::startTask(0)).then(cnd::acquire(0))
    .then(cnd::pass(0, false)).then(cnd::settle(0)).then(cnd::ciReport(0, "pass")).then(cnd::lastDone(0))
    .then(cnd::reportDefect(0)).then(cnd::merge(0)).then(cnd::close).expect(cnd::viol.contains("closeOnlyWhenDone"))

  run confirmStaleTest = vc::initPlan(stale).then(vc::stop(0)).then(vc::restart(0)).then(vc::startTask(0))
    .then(vc::acquire(0)).then(vc::pass(0, false)).then(vc::settle(0)).then(vc::tellAttested(0))
    .then(vc::acquire(1)).then(vc::pass(1, true))
    .then(vc::settle(0)).then(vc::ciReport(0, "pass")).expect(vc::viol.contains("completion"))
  run substituteTest = vs::initPlan(oldinput).then(vs::stop(0)).then(vs::restart(0)).then(vs::startTask(0))
    .then(vs::acquire(0)).then(vs::pass(0, true)).then(vs::settle(0)).then(vs::acquire(1)).then(vs::pass(1, false))
    .then(vs::settle(0)).then(vs::tellAttested(0)).then(vs::ciReport(0, "pass")).then(vs::lastDone(0))
    .then(vs::reportDefect(0)).then(vs::startTask(1)).then(vs::acquire(2)).then(vs::pass(2, true)).then(vs::settle(1))
    .then(vs::acquire(3)).then(vs::reportFailure(3, Set(1), -1)).then(vs::settle(1)).then(vs::acquire(2))
    .then(vs::pass(2, true)).then(vs::settle(1)).then(vs::acquire(3)).then(vs::ciReport(1, "pass"))
    .expect(vs::viol.contains("completion"))
  run lateDefectTest = vl::initPlan(multitarget).then(vl::stop(0)).then(vl::restart(0)).then(vl::startTask(0))
    .then(vl::acquire(0)).then(vl::pass(0, true)).then(vl::settle(0))
    .then(vl::startTask(1)).then(vl::acquire(1)).then(vl::pass(1, true)).then(vl::settle(1))
    .then(vl::startTask(2)).then(vl::acquire(2)).then(vl::pass(2, false)).then(vl::settle(2))
    .then(vl::tellAttested(0)).then(vl::tellAttested(1)).then(vl::takeHead(2))
    .then(vl::ciReport(0, "pass")).then(vl::lastDone(0)).then(vl::reportDefect(0))
    .then(vl::ciReport(1, "fail")).then(vl::startFix(1)).then(vl::runFix(1)).then(vl::endFix(1, true)).then(vl::afterFix(1))
    .then(vl::confirm(2, 0)).then(vl::acquire(2)).then(vl::reportFailure(2, Set(0, 1), -1)).then(vl::settle(2))
    .then(vl::acquire(1)).then(vl::pass(1, true)).then(vl::settle(1))
    .then(vl::rejoin(2)).then(vl::acquire(2)).then(vl::pass(2, false)).then(vl::settle(2))
    .then(vl::tellAttested(1)).then(vl::takeHead(2)).then(vl::ciReport(1, "pass")).then(vl::lastDone(1))
    .then(vl::ciReport(2, "pass")).expect(vl::viol.contains("completion"))
  run serializeJoinedTest = vj::initPlan(serial).then(vj::startTask(0)).then(vj::acquire(0)).then(vj::acquire(1))
    .expect(vj::viol.contains("oneStepPerAgent"))
  run notifyHeadTest = vn::initPlan(earlyPlan).then(vn::stop(0)).then(vn::restart(0)).then(vn::startTask(0))
    .then(vn::acquire(0)).then(vn::pass(0, true)).then(vn::settle(0)).then(vn::startTask(2)).then(vn::startTask(1))
    .then(vn::acquire(1)).then(vn::pass(1, true)).then(vn::settle(1)).then(vn::ciReport(0, "pass"))
    .then(vn::lastDone(0)).then(vn::ciReport(1, "pass")).then(vn::lastDone(1)).then(vn::merge(1))
    .then(vn::reportDefect(1)).then(vn::acquire(2)).then(vn::pass(2, false)).then(vn::settle(2))
    .then(vn::ciReport(2, "pass")).expect(vn::viol.contains("completion"))
  run adoptHeadTest = va::initPlan(earlyChain).then(va::startTask(0)).then(va::acquire(0)).then(va::pass(0, true))
    .then(va::settle(0)).then(va::startTask(2)).then(va::acquire(2)).then(va::pass(2, false)).then(va::settle(2))
    .then(va::ciReport(2, "pass")).then(va::lastDone(2)).then(va::startTask(3)).then(va::acquire(3))
    .then(va::pass(3, false)).then(va::settle(3)).then(va::ciReport(3, "pass")).then(va::lastDone(3))
    .then(va::merge(3)).expect(va::viol.contains("attestedMerge"))
  run targetsDoneTest = vt::initPlan(afterAttester).then(vt::stop(0)).then(vt::restart(0)).then(vt::startTask(0))
    .then(vt::acquire(0)).then(vt::pass(0, true)).then(vt::settle(0)).then(vt::startTask(1)).then(vt::acquire(1))
    .then(vt::pass(1, false)).then(vt::settle(1)).then(vt::tellAttested(0)).then(vt::takeHead(1))
    .then(vt::ciReport(1, "pass")).then(vt::lastDone(1)).then(vt::reportDefect(1)).then(vt::ciReport(0, "fail"))
    .then(vt::startFix(0)).then(vt::runFix(0)).then(vt::endFix(0, true)).then(vt::afterFix(0)).then(vt::ciReport(0, "pass"))
    .then(vt::startTask(2)).then(vt::acquire(2)).then(vt::pass(2, false)).then(vt::settle(2)).then(vt::ciReport(2, "pass"))
    .expect(vt::viol.contains("completion"))

  run refuseCycleTest = rc::initPlan(plainCycle).then(rc::stop(0)).then(rc::restart(0))
    .expect(rc::viol.contains("completion"))
  run refuseNeedsPartTest = rp::initPlan(needsPart).then(rp::stop(0)).then(rp::restart(0))
    .expect(rp::viol.contains("completion"))
  run refuseStepsAndOwnerTest = ro::initPlan(ownerAndImplementation).then(ro::stop(0)).then(ro::restart(0))
    .then(ro::startTask(0)).then(ro::subReport(0)).then(ro::ciReport(0, "pass"))
    .expect(ro::viol.contains("completion"))
  run refuseUnattestedTest = ru::initPlan(noAttester).then(ru::startTask(0)).then(ru::acquire(0)).then(ru::pass(0, true))
    .then(ru::settle(0)).then(ru::ciReport(0, "pass")).then(ru::lastDone(0)).then(ru::merge(0))
    .expect(Set("attestedDone", "attestedMerge").subseteq(ru::viol))
  run refuseAttesterKeyedTest = rk::initPlan(bothAuthor).then(rk::stop(0)).then(rk::restart(0)).then(rk::startTask(0))
    .then(rk::acquire(0)).then(rk::pass(0, true)).then(rk::settle(0)).then(rk::acquire(1))
    .then(rk::reportFailure(1, Set(0), -1)).then(rk::settle(0)).then(rk::acquire(0)).then(rk::pass(0, true))
    .then(rk::settle(0)).then(rk::acquire(1)).then(rk::ciReport(0, "pass")).expect(rk::viol.contains("completion"))
  run refuseMergeWaitTest = rm::initPlan(refusedMerge).then(rm::stop(0)).then(rm::restart(0)).then(rm::startTask(0))
    .then(rm::acquire(0)).then(rm::pass(0, true)).then(rm::settle(0)).then(rm::ciReport(0, "pass"))
    .expect(rm::viol.contains("completion"))
  run refuseWaitCycleTest = rw::initPlan(mergeCycle).then(rw::stop(0)).then(rw::restart(0)).then(rw::startTask(0))
    .then(rw::acquire(0)).then(rw::pass(0, true)).then(rw::settle(0)).then(rw::ciReport(0, "pass"))
    .then(rw::startTask(1)).then(rw::acquire(1)).then(rw::pass(1, true)).then(rw::settle(1)).then(rw::ciReport(1, "pass"))
    .expect(rw::viol.contains("completion"))
  run disableSubReportTest = asr::initPlan(nested).then(asr::stop(0)).then(asr::restart(0)).then(asr::startTask(0))
    .then(asr::startTask(1)).then(asr::acquire(0)).then(asr::pass(0, true)).then(asr::settle(1))
    .then(asr::acquire(1)).then(asr::pass(1, false)).then(asr::settle(1)).then(asr::ciReport(1, "pass")).then(asr::lastDone(1))
    .then(asr::startTask(2)).then(asr::acquire(2)).then(asr::pass(2, true)).then(asr::settle(2))
    .then(asr::acquire(3)).then(asr::pass(3, false)).then(asr::settle(2)).then(asr::ciReport(2, "pass")).then(asr::lastDone(2))
    .then(asr::reportDefect(2)).then(asr::ciReport(0, "pass"))
    .expect(asr::viol.contains("completion") and not(asr::didSubReport))
}
