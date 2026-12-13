// The deeper run's simulation (R4 of the issue's spec): the approved text, every interleaving of its
// plans, every bound 1 on each example plan of examples.qnt, each corpus plan and each plan of the
// sim12 family (plans/sim12.qnt: twelve tasks of steps and 24 steps, under sub-owners in up to three
// levels), and the setups of examples.qnt (FIXTURES and WITNESSES) with their own bounds: each setup
// that sets `reduce` (every fixture but `stopped`, `stopped-defect` and `shared-part`, and the last
// of WITNESSES) with every move of Legion to quiescence (REDUCE_OUTSIDE `all`: REDUCE_ALL), and
// every other setup with every interleaving. It drops no fault (DROP "", FOCUS Set()).
module sim_deep {
  import plan_form.REDUCE_ALL from "./plan_form"
  import examples.examplePlans from "./examples"
  import examples.FIXTURES from "./examples"
  import examples.WITNESSES from "./examples"
  import corpus.CORPUS from "./corpus/all"
  import plans_sim12 as sim12 from "./plans/sim12"
  import workflow(PLANS = examplePlans.concat(CORPUS).concat(sim12::PLANS),
    TEXTS = Set("approved"), SETUPS = FIXTURES.concat(WITNESSES),
    DROP = "", FOCUS = Set(), REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1,
    MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as wf from "./workflow"

  action init = wf::init
  action step = wf::step

  // Every property is a plain definition: a check names the ones it checks (`--invariant=<name>`).
  val attestedDone = wf::attestedDone
  val lastStepPass = wf::lastStepPass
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
  val versionEditable = wf::versionEditable
  val versionOwned = wf::versionOwned
  val versionReferences = wf::versionReferences
  val identity = wf::identity
  val composedWaits = wf::composedWaits
  val handoverAndClaims = wf::handoverAndClaims
  val childWaitsAndReadiness = wf::childWaitsAndReadiness
  val dispositionRetained = wf::dispositionRetained
  val returnAccounting = wf::returnAccounting
  val verificationLifecycle = wf::verificationLifecycle
  val defectNotice = wf::defectNotice
  val externalInterruption = wf::externalInterruption

  val didMerge = wf::didMerge
  val didReturnAfterAttestation = wf::didReturnAfterAttestation
  val didFix = wf::didFix
  val didFixNoCommit = wf::didFixNoCommit
  val didStalePass = wf::didStalePass
  val didSubReport = wf::didSubReport
  val didAddPart = wf::didAddPart
  val didStopAndRestart = wf::didStopAndRestart
  val didRestartedDone = wf::didRestartedDone
  val didClose = wf::didClose
  val didNoticeFailed = wf::didNoticeFailed
  val didTakeHead = wf::didTakeHead
  val didAgentWait = wf::didAgentWait
  val didRetro = wf::didRetro
  val didMergeRefused = wf::didMergeRefused
  val didDefect = wf::didDefect
  val didDefectNotice = wf::didDefectNotice
  val didNextChange = wf::didNextChange
  val didStopNoReturn = wf::didStopNoReturn
  val didEarlyStart = wf::didEarlyStart
  val didJoinedReturn = wf::didJoinedReturn
  val didSubstitute = wf::didSubstitute
  val didConfirm = wf::didConfirm
  val didLateDefect = wf::didLateDefect
  val didVersion = wf::didVersion
  val didCancellation = wf::didCancellation
  val didDispositionRefused = wf::didDispositionRefused
  val didQualifiedNeed = wf::didQualifiedNeed
  val didCompositionRefused = wf::didCompositionRefused
  val didHandover = wf::didHandover
  val didSubsetClaim = wf::didSubsetClaim
  val didCanonicalAdmission = wf::didCanonicalAdmission
  val didChildBoundary = wf::didChildBoundary
  val didReadyBeforeVerification = wf::didReadyBeforeVerification
  val didLegacyScoped = wf::didLegacyScoped
  val didCanonicalPart = wf::didCanonicalPart
  val didManualClose = wf::didManualClose
  val didSessionReplacement = wf::didSessionReplacement
  val didCanonicalize = wf::didCanonicalize
  val didOwnerOnly = wf::didOwnerOnly
  val didTransfer = wf::didTransfer
  val didInterruptionRecovery = wf::didInterruptionRecovery
  val didOwnDefectRecovery = wf::didOwnDefectRecovery
}
