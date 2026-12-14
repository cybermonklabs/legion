module deep_breaks_measure_replay {
  import v44_input.named from "./v44_cases"
  import examples.childRequest from "./examples"
  import v44_cases(CASE = named("ordinary-root"), FAULT = "") as root from "./v44_cases"
  import v44_cases(CASE = named("ordinary-child"), FAULT = "") as child from "./v44_cases"
  import v44_cases(CASE = named("detached-child"), FAULT = "") as detached from "./v44_cases"
  import v44_cases(CASE = named("ordinary-child"), FAULT = "") as sim from "./v44_cases"

  action rootBeforePass = root::init.then(root::start(0))
    .then(root::group(0, 0, true)).then(root::group(0, 1, false))
    .then(root::start(1)).then(root::tell(0)).then(root::manualClose)
    .then(root::requestNewWork("person")).then(root::start(0))
    .then(root::group(0, 0, true)).then(root::acquire(1))
    .expect(root::state.graph.runs.get(0) == 1 and
      root::state.head.get(0) == Set(1, 91) and root::safe)

  run group46FreshPassKeepsMeasureDecreasingTest = rootBeforePass
    .then(root::pass(1, false))
    .expect(root::state.rep.get(1).rd == Set(1, 91) and root::safe)

  action childBeforePass = child::init.then(child::start(0)).then(child::start(1))
    .then(child::start(2)).then(child::start(3)).then(child::start(4))
    .then(child::group(1, 0, true)).then(child::group(1, 1, false))
    .then(child::tell(1)).then(child::personCloses(1))
    .then(child::requestWork(childRequest)).then(child::start(0)).then(child::start(1))
    .then(child::group(1, 0, true)).then(child::acquire(1))
    .expect(child::state.graph.runs.get(1) == 1 and
      child::state.head.get(1) == Set(1, 91) and child::safe)

  run group47FreshPassKeepsMeasureDecreasingTest = childBeforePass
    .then(child::pass(1, false))
    .expect(child::state.rep.get(1).rd == Set(1, 91) and child::safe)

  action detachedBeforePass = detached::init.then(detached::start(0)).then(detached::start(1))
    .then(detached::start(2)).then(detached::start(3)).then(detached::start(4))
    .then(detached::group(1, 0, true)).then(detached::group(1, 1, false))
    .then(detached::tell(1)).then(detached::personCloses(1))
    .then(detached::requestWork(childRequest.with("active", false)))
    .then(detached::start(0)).then(detached::start(1))
    .then(detached::group(1, 0, true)).then(detached::acquire(1))
    .expect(detached::state.graph.containment.get(1) == -1 and
      detached::state.head.get(1) == Set(1, 91) and detached::safe)

  run group48FreshPassKeepsMeasureDecreasingTest = detachedBeforePass
    .then(detached::pass(1, false))
    .expect(detached::state.rep.get(1).rd == Set(1, 91) and detached::safe)

  action simBeforePass = sim::init.then(sim::start(4)).then(sim::acquire(3))
    .then(sim::start(0)).then(sim::start(2)).then(sim::start(3)).then(sim::start(1))
    .then(sim::acquire(0)).then(sim::acquire(2)).then(sim::pass(2, false))
    .then(sim::settle(3)).then(sim::pass(0, true)).then(sim::settle(1))
    .then(sim::acquire(1)).then(sim::manualClose).then(sim::pass(1, false))
    .then(sim::settle(1)).then(sim::tell(1)).then(sim::personCloses(1))
    .then(sim::requestWork(childRequest)).then(sim::start(0)).then(sim::start(1))
    .then(sim::group(1, 0, true)).then(sim::acquire(1))
    .expect(sim::state.closed == Set(0) and sim::state.head.get(1) == Set(1, 91) and sim::safe)

  run simDeepFreshPassKeepsMeasureDecreasingTest = simBeforePass
    .then(sim::pass(1, false))
    .expect(sim::state.rep.get(1).rd == Set(1, 91) and sim::safe)

  run reopenedRunCanFinishAfterFreshAttestationTest = rootBeforePass
    .then(root::pass(1, false)).then(root::settle(0)).then(root::tell(0))
    .then(root::ci(0)).then(root::last(0))
    .expect(root::phaseOf(0) == "done" and root::safe)

  run freshAttestationRefusesAnotherReplayTest = rootBeforePass
    .then(root::pass(1, false)).then(root::settle(0))
    .then(root::confirm(0, 1).fail())
}
