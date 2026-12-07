// The deep run's setups part, its run at the family's bounds for the second variant (R4 of the issue's spec;
// README.md, "Run it"): INFRA-1232 normal alone, bound as a shard's main module of the family ci_shape_1232 is
// (gen/families.ts, renderShardMain): one failed report for each step and no other act of the environment or the
// owner, under the deep run's reduction (REDUCE, the scope `chains+uncoded`), with no setup and no witness. A
// `violate` property counts as broken over the family only by a counterexample at these bounds, and INFRA-1232
// normal is a plan of the family, so each break of this run is a break of the family in this text.
module family_1232_variant2 {
  import plan_form.REDUCE_CHAINS_UNCODED from "./plan_form"
  import corpus_INFRA_1232_normal as plan from "./corpus/INFRA-1232-normal"
  import workflow(PLANS = [plan::PLAN], TEXTS = Set("variant2"), SETUPS = List(), DROP = "", FOCUS = "",
    REDUCE = true, REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = false) as wf from "./workflow"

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
