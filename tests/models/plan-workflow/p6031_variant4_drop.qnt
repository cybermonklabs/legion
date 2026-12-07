// Scratch (INFRA-6542, not committed): the control of variant4 on p6031: the family plan alone, variant4 with v4-return-ends-replay dropped, the family's bounds.
module p6031_variant4_drop {
  import plan_form.REDUCE_CHAINS_UNCODED from "./plan_form"
  import plans_ci_shape_1232_shard16_15 as shard from "./shards/plans_15"
  import workflow(PLANS = [shard::p376], TEXTS = Set("variant4"), SETUPS = List(), DROP = "v4-return-ends-replay", FOCUS = "",
    REDUCE = true, REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = false) as wf from "./workflow"
  action init = wf::init
  action step = wf::step
  val attestedMerge = wf::attestedMerge
  val onlyAllowedStarts = wf::onlyAllowedStarts
  val oneRetroPerMerge = wf::oneRetroPerMerge
  val completion = wf::completion
  val noSilentStuck = wf::noSilentStuck
  // The 16 hold properties, for one run together.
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
