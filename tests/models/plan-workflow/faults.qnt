// One dropped predicate, unchanged smoke bounds: the instance that each fault test of
// faults_test.qnt runs. Tests select plans explicitly. REDUCED binds workflow.qnt's REDUCE, with
// every move of Legion in its scope (`all`: REDUCE_ALL); faults_test.qnt runs each fault both ways. No merge is
// refused: the last step of a task that merges by itself starts its merger once each step that attests the task
// has a current pass at its head (workflow.qnt, rule merger-at-attested), and GitHub's refusal of that merge would
// stop a task that has no implementation step, with its owner told, where a fault leaves it waiting.
module fault_basis {
  const POLICY: str
  const FAULT: str
  const REDUCED: bool
  const CI_FAILURES: int
  import plan_form.REDUCE_ALL from "./plan_form"
  import examples.examplePlans from "./examples"
  import workflow(PLANS = examplePlans, TEXTS = Set(POLICY), SETUPS = List(), DROP = FAULT, FOCUS = Set(),
    REDUCE = REDUCED, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = CI_FAILURES, CLEANUPS = 1,
    MERGE_REFUSALS = 0, STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as wf from "./workflow"
  invariant completion = wf::completion
  invariant restartable = wf::restartable

  // Forward the instantiated definitions: re-exports can resolve the unbound module.
  val viol = wf::viol
  val didSubReport = wf::didSubReport
  action initPlan(p) = wf::initPlan(p)
  action startTask(t) = wf::startTask(t)
  action acquire(s) = wf::acquire(s)
  action pass(s, b) = wf::pass(s, b)
  action reportFailure(s, ts, g) = wf::reportFailure(s, ts, g)
  action settle(t) = wf::settle(t)
  action rejoin(t) = wf::rejoin(t)
  action confirm(t, g) = wf::confirm(t, g)
  action stop(t) = wf::stop(t)
  action restart(t) = wf::restart(t)
  action ciReport(t, res) = wf::ciReport(t, res)
  action startFix(t) = wf::startFix(t)
  action runFix(t) = wf::runFix(t)
  action endFix(t, pushes) = wf::endFix(t, pushes)
  action afterFix(t) = wf::afterFix(t)
  action lastDone(t) = wf::lastDone(t)
  action merge(t) = wf::merge(t)
  action subReport(t) = wf::subReport(t)
  action reportDefect(t) = wf::reportDefect(t)
  action tellAttested(t) = wf::tellAttested(t)
  action takeHead(t) = wf::takeHead(t)
  action endMerger(t) = wf::endMerger(t)
  action nextChange = wf::nextChange(0)
  action close = wf::close(0)
  // R22 and the Design: the default steps of a next change's task t, from its first step s0 (workflow.qnt,
  // `defaultNextWork`), up to its merge, in an order that the reduction allows.
  action runDefaultChange(t, s0) = startTask(t).then(acquire(s0)).then(pass(s0, false)).then(settle(t))
    .then(acquire(s0 + 1)).then(pass(s0 + 1, true)).then(settle(t)).then(acquire(s0 + 2)).then(acquire(s0 + 3))
    .then(pass(s0 + 2, false)).then(pass(s0 + 3, false)).then(settle(t)).then(tellAttested(t)).then(acquire(s0 + 4))
    .then(pass(s0 + 4, false)).then(settle(t)).then(lastDone(t)).then(merge(t))
}
