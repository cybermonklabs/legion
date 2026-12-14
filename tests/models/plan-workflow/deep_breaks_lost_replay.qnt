module deep_breaks_lost_replay {
  import v44_input.named from "./v44_cases"
  import v44_cases(CASE = named("composition-interruption-defect-route"), FAULT = "") as route from "./v44_cases"

  action continuationRunning = route::init.then(route::start(0)).then(route::start(1))
    .then(route::acquire(0)).then(route::check(1, 0)).then(route::pass(0, true))
    .then(route::settle(1)).then(route::report(1, false)).then(route::settle(1))
    .then(route::ci(1)).then(route::tell(1)).then(route::last(1)).then(route::subReport(0))
    .then(route::start(2)).then(route::group(2, 2, false)).then(route::ci(2))
    .then(route::last(2)).then(route::endRetro(2, true))
    .then(route::ci(0)).then(route::last(0)).then(route::merge(2)).then(route::endMerger(2))
    .then(route::nextChange).then(route::start(4))
    .expect(route::state.present == Set(0, 1, 2, 4) and route::phaseOf(4) == "run" and
      route::state.defects.exists(d => d.task == 2 and d.state == "next" and d.work == Map(4 -> 0)) and
      route::safe)

  action removedWriterBeforeClose = continuationRunning.then(route::version).then(route::start(3))
    .then(route::group(4, 4, false)).then(route::group(4, 5, true))
    .expect(route::state.present == Set(0, 1, 2, 3) and route::state.writes.get(5) == 1 and
      route::state.head.get(4) == Set(1, 51) and route::state.mainSet == Set(1) and
      route::phaseOf(3) == "run" and route::state.pos.get(3) == 0 and
      route::phaseOf(4) == "run" and route::state.pos.get(4) == 2 and route::safe)

  run group55PersonalCloseDoesNotLoseWorkTest = removedWriterBeforeClose
    .then(route::manualClose).expect(route::noLostWork)
}
