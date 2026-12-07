// Throwaway measurement of INFRA-6542 (not for merge): INFRA-1232 normal alone at the family's bounds
// (renderShardMain's bounds), under the text "variant2", for the 16 hold and the 5 violate properties.
module fam1232_variant2_0 {
  import plan_form.REDUCE_CHAINS_UNCODED from "./plan_form"
  import corpus_INFRA_1232_normal as plan from "./corpus/INFRA-1232-normal"
  import workflow(PLANS = [plan::PLAN], TEXTS = Set("variant2"), SETUPS = List(), DROP = "", FOCUS = "",
    REDUCE = true, REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = false) as wf from "./workflow"
  action init = wf::init
  action step = wf::step
  val attestedDone = wf::attestedDone
  val noOwnPass = wf::noOwnPass
  val oneStepPerAgent = wf::oneStepPerAgent
  val startOrder = wf::startOrder
  val mergeOrder = wf::mergeOrder
  val doneStays = wf::doneStays
  val noLostWork = wf::noLostWork
  val oneFixPerHead = wf::oneFixPerHead
  val fixAlone = wf::fixAlone
  val closeOnlyWhenDone = wf::closeOnlyWhenDone
  val restartable = wf::restartable
  val completionOnFixtures = wf::completionOnFixtures
  val onlyAllowedStartsOnFixtures = wf::onlyAllowedStartsOnFixtures
  val oneRetroPerMergeOnFixtures = wf::oneRetroPerMergeOnFixtures
  val attestedMergeOnFixtures = wf::attestedMergeOnFixtures
  val measureDecreases = wf::measureDecreases
  val attestedMerge = wf::attestedMerge
  val onlyAllowedStarts = wf::onlyAllowedStarts
  val oneRetroPerMerge = wf::oneRetroPerMerge
  val completion = wf::completion
  val noSilentStuck = wf::noSilentStuck
}
