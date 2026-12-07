// The fast check's module for the approved text alone (R4 of the issue's spec; README.md, "Run it"):
// plan_workflow.qnt with TEXTS and SETUPS cut to the text `approved`, so that the fast check's hold
// run and its violate runs of this text check this text's plans and setups only. Init weights the
// setup draw as plan_workflow.qnt does, with the weights of this text's setups.
module fast_approved {
  import plan_form.REDUCE_ALL from "./plan_form"
  import examples.FIXTURES from "./examples"
  import examples.WITNESSES from "./examples"
  import corpus_INFRA_1232_normal as INFRA_1232_normal from "./corpus/INFRA-1232-normal"
  import workflow(PLANS = [INFRA_1232_normal::PLAN], TEXTS = Set("approved"),
    SETUPS = FIXTURES.concat(WITNESSES).select(r => r.text == "approved"), DROP = "", FOCUS = "", REDUCE = true,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0,
    DEFECTS = 0, WITNESS_FLAGS = true) as wf from "./workflow"

  pure val WEIGHTS: str -> int = Map(
    "done-target-refused" -> 225,
    "retro-refused" -> 12,
    "default" -> 24,
    "independent" -> 12,
    "add-part" -> 10,
    "defect" -> 5,
    "forward-return" -> 4
  )
  pure def weight(name: str): int = if (WEIGHTS.keys().contains(name)) WEIGHTS.get(name) else 1

  action init = {
    val weightedPlans = wf::planSetups.map(r => ("", r.text, 0))
    val weightedOwn = wf::ownSetups
      .map(r => 0.to(weight(r.name) - 1).map(copy => (r.name, r.text, copy))).flatten()
    nondet pick = weightedPlans.union(weightedOwn).oneOf()
    nondet r = wf::setups.filter(u => u.name == pick._1 and u.text == pick._2).oneOf()
    wf::initSetup(r)
  }
  action step = wf::step

  // The hold properties, checked together, and the violate properties, each alone.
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
