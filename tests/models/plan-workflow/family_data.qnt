// The module the deep run compiles once to TLA+ for each of its TLC parts on the family's bounds (README.md, "The
// deep run's parts"): `workflow` bound as a shard's main module of the family ci_shape_1232 is (gen/families.ts,
// shardMainImports), one failed report for each step and no other act of the environment or the owner, under the
// deep run's reduction (REDUCE, the scope `chains+uncoded`), with no setup and no witness, in the approved text, on
// the plans FAMILY_PLANS. FAMILY_PLANS is a constant, so the compiled module holds no plan: TLC binds it to the
// plans of a part, the definition PlansData of the data module that gen/families.ts writes for a shard or a corpus
// plan, through the configuration line `CONSTANT FAMILY_PLANS <- PlansData` (.github/scripts/quint-check.sh, its
// tlc-data kind). A compile of this model takes about an hour, and a compile with the plans in it as long, so the
// deep run compiles this module once and each part reads its plans as data.
module family_data {
  import plan_form.* from "./plan_form"
  const FAMILY_PLANS: List[Plan]
  import workflow(PLANS = FAMILY_PLANS, TEXTS = Set("approved"), SETUPS = List(), DROP = "", FOCUS = "",
    REDUCE = true, REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0,
    STOPS = 0, VERSIONS = 0, DEFECTS = 0, WITNESS_FLAGS = false) as wf from "./workflow"

  action init = wf::init
  action step = wf::step

  // Every property, by its name, as a shard's main module declares them: TLC's configuration names the ones a run
  // checks.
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
