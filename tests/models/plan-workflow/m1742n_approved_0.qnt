// Throwaway measurement module of INFRA-6542 (not for merge): INFRA-1742-normal alone under the text "approved", bound as a family
// shard's main module is: one failed report for each step, no other act, the deeper run's reduction, SHARD_HOLDS.
module m1742n_approved_0 {
  import plan_form.REDUCE_CHAINS_UNCODED from "./plan_form"
  import corpus_INFRA_1742_normal as plan from "./corpus/INFRA-1742-normal"
  import workflow(PLANS = [plan::PLAN], TEXTS = Set("approved"), SETUPS = List(), DROP = "", FOCUS = "",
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
}
