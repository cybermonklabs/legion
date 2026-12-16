// The deeper run's exhaustive check (R4 of the issue's spec; TLC): the approved text, the moves of
// Legion to quiescence but those of REDUCE_CHAINS_UNCODED (REDUCE, with the scope `chains+uncoded`:
// only the two chains that one transaction of today's daemon makes and the moves with no daemon code
// yet; README.md, "Reductions"), the setups of examples.qnt (FIXTURES, WITNESSES and REFUSED_EXAMPLES)
// with their own bounds, and the corpus plan INFRA-1232 normal with one failed report for each step,
// one refused merge for each task and one defect that the retro or the merger may report.
// Its DROP and FOCUS are constants that TLC's run binds, so that one compile of this module serves
// each run: DROP "" and FOCUS Set() for the setups part's whole hold, which drops no fault and starts
// from every admitted setup; a refusal probe sets DROP to a refusal fault or a probe of workflow.qnt
// (`refusalFaults`, `refusalProbes`), which lets in a refused plan, and FOCUS to the singleton set of
// the one setup it checks, which names no plan of PLANS. A FOCUS of several names selects each setup
// and each plan it names; the corpus plan's name is "INFRA-1232-normal". Ordinary refusal probes
// preserve runtime rules; `probe-keyed-as-written` alone also drops `v-substitute`, so each keyed step
// uses its written agent. With DROP "" Legion refuses each setup of REFUSED_EXAMPLES, so the hold's
// state space is the one without them. TLC runs each module alone in its file: `quint verify` writes
// the types of every module of its file in one string.
module deep {
  import plan_form.REDUCE_CHAINS_UNCODED from "./plan_form"
  import examples.FIXTURES from "./examples"
  import examples.WITNESSES from "./examples"
  import examples.REFUSED_EXAMPLES from "./examples"
  import corpus_INFRA_1232_normal as INFRA_1232_normal from "./corpus/INFRA-1232-normal"
  const DROP: str
  const FOCUS: Set[str]
  import workflow(PLANS = [INFRA_1232_normal::PLAN],
    TEXTS = Set("approved"),
    SETUPS = FIXTURES.concat(WITNESSES).concat(REFUSED_EXAMPLES), DROP = DROP, FOCUS = FOCUS, REDUCE = true,
    REDUCE_OUTSIDE = REDUCE_CHAINS_UNCODED, K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 1, STOPS = 0,
    VERSIONS = 0, DEFECTS = 1, WITNESS_FLAGS = true) as wf from "./workflow"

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
