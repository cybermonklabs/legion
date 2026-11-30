// The ci exhaustive check (tests/models/manifest.json, depth ci, TLC): the three texts, every move of
// Legion to quiescence (REDUCE, with the scope `all`: REDUCE_ALL), the setups of examples.qnt
// (FIXTURES and WITNESSES) with their own bounds, and the corpus plan INFRA-1232 normal with one
// failed report per step and no other act of the environment or the owner. TLC runs each module
// alone in its file: `quint verify` writes the types of every module of its file in one string. A
// fault's patch changes drop.qnt.
module plan_workflow {
  import drop.DROP from "./drop"
  import drop.FOCUS from "./drop"
  import plan_form.REDUCE_ALL from "./plan_form"
  import examples.FIXTURES from "./examples"
  import examples.WITNESSES from "./examples"
  import corpus_INFRA_1232_normal as INFRA_1232_normal from "./corpus/INFRA-1232-normal"
  import workflow(PLANS = [INFRA_1232_normal::PLAN], TEXTS = Set("approved", "variant", "variant2"),
    SETUPS = FIXTURES.concat(WITNESSES), DROP = DROP, FOCUS = FOCUS, REDUCE = true, REDUCE_OUTSIDE = REDUCE_ALL,
    K = 1, CI_FAILS = 0, CLEANUPS = 0, MERGE_REFUSALS = 0, STOPS = 0, VERSIONS = 0, DEFECTS = 0,
    WITNESS_FLAGS = true) as wf from "./workflow"

  action init = wf::init
  action step = wf::step

  // Every property is a plain definition: the runner names the ones it checks (`--invariant=<name>`).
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
