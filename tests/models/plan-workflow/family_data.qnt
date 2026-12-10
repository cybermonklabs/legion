// Experimental compile-once facade for generated deep family parts.
// TLC supplies FAMILY_PLANS through CONSTANT FAMILY_PLANS <- PlansData.
module family_data {
  import plan_form.* from "./plan_form"
  const FAMILY_PLANS: List[Plan]
  import workflow(PLANS = FAMILY_PLANS, TEXTS = Set("approved"), SETUPS = List(), DROP = "", FOCUS = "",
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
  val returnAccounting = wf::returnAccounting
  val verificationLifecycle = wf::verificationLifecycle
  val defectNotice = wf::defectNotice
  val versionEditable = wf::versionEditable
  val versionOwned = wf::versionOwned
  val versionReferences = wf::versionReferences
  val identity = wf::identity
  val composedWaits = wf::composedWaits
  val handoverAndClaims = wf::handoverAndClaims
  val childWaitsAndReadiness = wf::childWaitsAndReadiness
  val dispositionRetained = wf::dispositionRetained
  val externalInterruption = wf::externalInterruption
  val attestedMerge = wf::attestedMerge
  val onlyAllowedStarts = wf::onlyAllowedStarts
  val oneRetroPerMerge = wf::oneRetroPerMerge
  val completion = wf::completion
  val noSilentStuck = wf::noSilentStuck
}
