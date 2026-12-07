// The deep run's setups part for the second variant alone (R4 of the issue's spec; README.md, "Run it"): deep.qnt
// with TEXTS and SETUPS cut to the text `variant2`, every other binding as deep.qnt has it (REDUCE_CHAINS_UNCODED,
// one failed report for each step, one refused merge for each task and one defect), so that the part's TLC runs of
// this text check this text's plan and setups only, and a break in another text leaves this text's results.
module deep_variant2 {
  import plan_form.REDUCE_CHAINS_UNCODED from "./plan_form"
  import examples.FIXTURES from "./examples"
  import examples.WITNESSES from "./examples"
  import corpus_INFRA_1232_normal as INFRA_1232_normal from "./corpus/INFRA-1232-normal"
  import workflow(PLANS = [INFRA_1232_normal::PLAN], TEXTS = Set("variant2"),
    SETUPS = FIXTURES.concat(WITNESSES).select(r => r.text == "variant2"), DROP = "", FOCUS = "", REDUCE = true,
    REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 1, STOPS = 0,
    VERSIONS = 0, DEFECTS = 1, WITNESS_FLAGS = true) as wf from "./workflow"

  action init = wf::init
  action step = wf::step

  // Every property, by its name: TLC's configuration names the ones a run checks (.github/scripts/quint-check.sh,
  // its tlc kind).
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
