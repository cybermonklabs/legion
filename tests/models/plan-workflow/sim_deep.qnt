// The deep simulation (tests/models/manifest.json, depth deep): both texts, every interleaving,
// every bound 1 on each corpus plan and each plan of the sim12 family (plans/sim12.qnt: up to twelve
// tasks and three levels of parts), and the setups of examples.qnt (FIXTURES and WITNESSES) with
// their own bounds. A fault's patch changes drop.qnt.
module sim_deep {
  import drop.DROP from "./drop"
  import examples.FIXTURES from "./examples"
  import examples.WITNESSES from "./examples"
  import corpus.CORPUS from "./corpus/all"
  import plans_sim12 as sim12 from "./plans/sim12"
  import workflow(PLANS = CORPUS.concat(sim12::PLANS), TEXTS = Set("approved", "variant"),
    SETUPS = FIXTURES.concat(WITNESSES), DROP = DROP, REDUCE = false, K = 1, CI_FAILS = 1, CLEANUPS = 1,
    MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1, DEFECTS = 1) as wf from "./workflow"

  action init = wf::init
  action step = wf::step

  invariant attestedDone = wf::attestedDone
  invariant attestedMerge = wf::attestedMerge
  invariant noOwnPass = wf::noOwnPass
  invariant oneStepPerAgent = wf::oneStepPerAgent
  invariant onlyAllowedStarts = wf::onlyAllowedStarts
  invariant startOrder = wf::startOrder
  invariant mergeOrder = wf::mergeOrder
  invariant doneStays = wf::doneStays
  invariant noLostWork = wf::noLostWork
  invariant oneFixPerHead = wf::oneFixPerHead
  invariant fixAlone = wf::fixAlone
  invariant oneRetroPerMerge = wf::oneRetroPerMerge
  invariant closeOnlyWhenDone = wf::closeOnlyWhenDone
  invariant completion = wf::completion
  invariant noSilentStuck = wf::noSilentStuck
  invariant restartable = wf::restartable
  invariant completionOnFixtures = wf::completionOnFixtures
  invariant onlyAllowedStartsOnFixtures = wf::onlyAllowedStartsOnFixtures
  invariant oneRetroPerMergeOnFixtures = wf::oneRetroPerMergeOnFixtures
  temporal terminates = wf::terminates

  observation didMerge = wf::didMerge
  observation didReturnAfterAttestation = wf::didReturnAfterAttestation
  observation didFix = wf::didFix
  observation didFixNoCommit = wf::didFixNoCommit
  observation didStalePass = wf::didStalePass
  observation didSubReport = wf::didSubReport
  observation didAddPart = wf::didAddPart
  observation didStopAndRestart = wf::didStopAndRestart
  observation didRestartedDone = wf::didRestartedDone
  observation didClose = wf::didClose
  observation didNoticeFailed = wf::didNoticeFailed
  observation didTakeHead = wf::didTakeHead
  observation didAgentWait = wf::didAgentWait
  observation didRetro = wf::didRetro
  observation didMergeRefused = wf::didMergeRefused
  observation didDefect = wf::didDefect
  observation didNextChange = wf::didNextChange
  observation didStopNoReturn = wf::didStopNoReturn
  observation didEarlyStart = wf::didEarlyStart
  observation didJoinedReturn = wf::didJoinedReturn
  observation didSubstitute = wf::didSubstitute
  observation didConfirm = wf::didConfirm
  observation didLateDefect = wf::didLateDefect
}
