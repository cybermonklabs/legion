// The deep exhaustive check (tests/models/manifest.json, depth deep, TLC): both texts, Legion's own
// actions to quiescence (REDUCE), the setups of examples.qnt (FIXTURES and WITNESSES) with their own
// bounds, and the corpus plans that TLC can hold with every bound 1. TLC runs each module alone in
// its file: `quint verify` writes the types of every module of its file in one string. A fault's
// patch changes drop.qnt.
module deep {
  import drop.DROP from "./drop"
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
    TEXTS = Set("approved", "variant"), SETUPS = FIXTURES.concat(WITNESSES), DROP = DROP, REDUCE = true, K = 1,
    CI_FAILS = 1, CLEANUPS = 1, MERGE_REFUSALS = 1, STOPS = 1, VERSIONS = 1, DEFECTS = 1) as wf from "./workflow"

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
