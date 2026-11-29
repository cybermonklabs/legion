// The deep exhaustive check (tests/models/manifest.json, depth deep, TLC): both texts, Legion's own
// actions to quiescence (REDUCE), the setups of examples.qnt (FIXTURES and WITNESSES) with their own
// bounds, and the corpus plans that TLC can hold with every bound 1. TLC runs each module alone in
// its file: `quint verify` writes the types of every module of its file in one string. A fault's
// patch changes drop.qnt.
module deep {
  import drop.DROP from "./drop"
  import drop.FOCUS from "./drop"
  import examples.FIXTURES from "./examples"
  import examples.WITNESSES from "./examples"
  import corpus_INFRA_1232_normal as INFRA_1232_normal from "./corpus/INFRA-1232-normal"
  import corpus_INFRA_1742_normal as INFRA_1742_normal from "./corpus/INFRA-1742-normal"
  import corpus_INFRA_2043_speed as INFRA_2043_speed from "./corpus/INFRA-2043-speed"
  import corpus_INFRA_3585_normal as INFRA_3585_normal from "./corpus/INFRA-3585-normal"
  import corpus_INFRA_4681_normal as INFRA_4681_normal from "./corpus/INFRA-4681-normal"
  import workflow(
    PLANS = [INFRA_1232_normal::PLAN, INFRA_1742_normal::PLAN, INFRA_2043_speed::PLAN, INFRA_3585_normal::PLAN,
      INFRA_4681_normal::PLAN],
    TEXTS = Set("approved", "variant"), SETUPS = FIXTURES.concat(WITNESSES), DROP = DROP, FOCUS = FOCUS,
    REDUCE = true, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1,
    DEFECTS = 1) as wf from "./workflow"

  action init = wf::init
  action step = wf::step

  // Every property is a plain definition: the runner names the one it checks (`--invariant=<name>`,
  // `--temporal=<name>`), and a check of `terminates` checks no invariant beside it.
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
  temporal terminates = wf::terminates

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
  val didNextChange = wf::didNextChange
  val didStopNoReturn = wf::didStopNoReturn
  val didEarlyStart = wf::didEarlyStart
  val didJoinedReturn = wf::didJoinedReturn
  val didSubstitute = wf::didSubstitute
  val didConfirm = wf::didConfirm
  val didLateDefect = wf::didLateDefect
}
