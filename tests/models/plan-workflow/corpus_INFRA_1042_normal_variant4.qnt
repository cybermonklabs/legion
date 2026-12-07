// The deep run's corpus part of INFRA-1042 normal under the fourth variant (R4 and R7 of the issue's spec;
// README.md, "Run it"): the corpus plan alone, with one failed report for each step and no other act of the
// environment or the owner, under the deep run's reduction (REDUCE, the scope `chains+uncoded`), with no setup and no
// witness, bound as a shard's main module of the family is (gen/families.ts, renderShardMain).
module corpus_INFRA_1042_normal_variant4 {
  import plan_form.REDUCE_CHAINS_UNCODED from "./plan_form"
  import corpus_INFRA_1042_normal as plan from "./corpus/INFRA-1042-normal"
  import workflow(PLANS = [plan::PLAN], TEXTS = Set("variant4"), SETUPS = List(), DROP = "", FOCUS = "",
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
