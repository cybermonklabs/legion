// The deep simulation (tests/models/manifest.json, depth deep): the three texts, every interleaving of its
// plans, every bound 1 on each example plan of examples.qnt, each corpus plan and each plan of the
// sim12 family (plans/sim12.qnt: twelve tasks of steps and 24 steps, under sub-owners in up to three
// levels), and the setups of examples.qnt (FIXTURES and WITNESSES) with their own bounds, each fixture
// with every move of Legion to quiescence (REDUCE_OUTSIDE `all`: REDUCE_ALL). A fault's patch changes
// drop.qnt.
module sim_deep {
  import drop.DROP from "./drop"
  import drop.FOCUS from "./drop"
  import plan_form.REDUCE_ALL from "./plan_form"
  import examples.examplePlans from "./examples"
  import examples.FIXTURES from "./examples"
  import examples.WITNESSES from "./examples"
  import corpus.CORPUS from "./corpus/all"
  import plans_sim12 as sim12 from "./plans/sim12"
  import workflow(PLANS = examplePlans.concat(CORPUS).concat(sim12::PLANS),
    TEXTS = Set("approved", "variant", "variant2"), SETUPS = FIXTURES.concat(WITNESSES), DROP = DROP, FOCUS = FOCUS,
    REDUCE = false, REDUCE_OUTSIDE = REDUCE_ALL, K = 1, CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1,
    VERSIONS = 1, DEFECTS = 1, WITNESS_FLAGS = true) as wf from "./workflow"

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
