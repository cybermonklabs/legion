// The deep run's simulator part for the second variant alone (R4 of the issue's spec; README.md, "Run it"):
// sim_deep.qnt with TEXTS and SETUPS cut to the text `variant2`, every other binding as sim_deep.qnt has it (the
// example plans, every corpus plan and the plans of plans/sim12.qnt, every bound 1, every move of Legion to
// quiescence), so that the part's simulator runs of this text check this text's plans and setups only, and a break in
// another text leaves this text's results.
module sim_deep_variant2 {
  import plan_form.REDUCE_ALL from "./plan_form"
  import examples.examplePlans from "./examples"
  import examples.FIXTURES from "./examples"
  import examples.WITNESSES from "./examples"
  import corpus.CORPUS from "./corpus/all"
  import plans_sim12 as sim12 from "./plans/sim12"
  import workflow(PLANS = examplePlans.concat(CORPUS).concat(sim12::PLANS), TEXTS = Set("variant2"),
    SETUPS = FIXTURES.concat(WITNESSES).select(r => r.text == "variant2"), DROP = "", FOCUS = "", REDUCE = false,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1, WITNESS_FLAGS = true) as wf from "./workflow"

  action init = wf::init
  action step = wf::step

  // Every property, by its name: a run names the ones it checks (`--invariants`, `--invariant`).
  val attestedDone = wf::attestedDone
  val attestedMerge = wf::attestedMerge
  val noOwnPass = wf::noOwnPass
  val oneStepPerAgent = wf::oneStepPerAgent
  val onlyAllowedStarts = wf::onlyAllowedStarts
  val startOrder = wf::startOrder
  val mergeOrder = wf::mergeOrder
  val doneStays = wf::doneStays
  val noLostWork = wf::noLostWork
  val oneFixPerHead = wf::oneFixPerHead
  val fixAlone = wf::fixAlone
  val oneRetroPerMerge = wf::oneRetroPerMerge
  val closeOnlyWhenDone = wf::closeOnlyWhenDone
  val completion = wf::completion
  val noSilentStuck = wf::noSilentStuck
  val restartable = wf::restartable
  val completionOnFixtures = wf::completionOnFixtures
  val onlyAllowedStartsOnFixtures = wf::onlyAllowedStartsOnFixtures
  val oneRetroPerMergeOnFixtures = wf::oneRetroPerMergeOnFixtures
  val attestedMergeOnFixtures = wf::attestedMergeOnFixtures
  val measureDecreases = wf::measureDecreases
}
