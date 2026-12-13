// The fast check's module (R4 of the issue's spec; README.md, "Run it"): the approved text, which states
// dispatch://INFRA-3570/spec at version 50, every move of Legion to quiescence (REDUCE, with the scope `all`:
// REDUCE_ALL), the setups of examples.qnt (FIXTURES and WITNESSES) with their own bounds, and the corpus plan
// INFRA-1232 normal with one failed report per step and no other act of the environment or the owner. It drops no
// fault (DROP "", FOCUS Set()). TLC runs each module alone in its file: `quint verify` writes the types of every
// module of its file in one string.
module plan_workflow {
  import plan_form.REDUCE_ALL from "./plan_form"
  import examples.FIXTURES from "./examples"
  import examples.WITNESSES from "./examples"
  import corpus_INFRA_1232_normal as INFRA_1232_normal from "./corpus/INFRA-1232-normal"
  import workflow(PLANS = [INFRA_1232_normal::PLAN],
    TEXTS = Set("approved"),
    SETUPS = FIXTURES.concat(WITNESSES), DROP = "", FOCUS = Set(), REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL,
    K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0, DEFECTS = 0,
    WITNESS_FLAGS = true) as wf from "./workflow"

  // The weights retained for the approved text's fixed-seed witness sampling. Only approved runs here; v37's
  // findings run in workflow_test.qnt, not in the fast check's simulator. TLC starts from the same setups without
  // a weight in state. A run of 30 steps reaches didCancellation from disposition-check about once in 28 runs, and
  // didTransfer from disposition-transfer about once in 22; no other setup reaches either as often. A run of 50
  // steps, the didOwnDefectRecovery call's bound, reaches that witness from composition-interruption-defect-route
  // about once in 15; no run of 30 steps reaches it. Their weights draw each about 140, 110 and 75 times in a
  // witness call's 2,000 samples, so that the simulator reaches all three: TLC's transpile of this module does not
  // end within a fast job.
  pure val WEIGHTS: str -> int = Map(
    "done-target-refused" -> 225,
    "retro-refused" -> 12,
    "late-defect-twice-1" -> 43,
    "default" -> 24,
    "independent" -> 12,
    "add-part" -> 10,
    "substitute" -> 6,
    "defect" -> 5,
    "forward-return" -> 4,
    "disposition-check" -> 36,
    "disposition-transfer" -> 29,
    "composition-interruption-defect-route" -> 20
  )
  pure def weight(name: str): int = if (WEIGHTS.keys().contains(name)) WEIGHTS.get(name) else 1

  action init = {
    val weightedPlans = wf::planSetups.map(r => ("", r.text, 0))
    val weightedOwn = wf::ownSetups
      .map(r => 0.to(weight(r.name) - 1).map(copy => (r.name, r.text, copy))).flatten()
    nondet pick = weightedPlans.union(weightedOwn).oneOf()
    nondet r = wf::setups.filter(u => u.name == pick._1 and u.text == pick._2).oneOf()
    wf::initSetup(r)
  }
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
