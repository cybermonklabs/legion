// The fast check's module for the second variant alone (R4 of the issue's spec; README.md, "Run it"):
// plan_workflow.qnt with TEXTS and SETUPS cut to the text `variant2`, so that the fast check's hold
// run and its violate runs of this text check this text's plans and setups only. No setup of this
// text has a weight in plan_workflow.qnt, so init draws the plan and each setup alike, as
// plan_workflow.qnt draws a setup of weight 1.
module fast_variant2 {
  import plan_form.REDUCE_ALL from "./plan_form"
  import examples.FIXTURES from "./examples"
  import examples.WITNESSES from "./examples"
  import corpus_INFRA_1232_normal as INFRA_1232_normal from "./corpus/INFRA-1232-normal"
  import workflow(PLANS = [INFRA_1232_normal::PLAN], TEXTS = Set("variant2"),
    SETUPS = FIXTURES.concat(WITNESSES).select(r => r.text == "variant2"), DROP = "", FOCUS = "", REDUCE = true,
    REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0,
    DEFECTS = 0, WITNESS_FLAGS = true) as wf from "./workflow"

  action init = {
    nondet r = wf::setups.oneOf()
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
