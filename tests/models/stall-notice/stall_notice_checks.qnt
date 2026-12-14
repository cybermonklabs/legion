// -*- mode: Bluespec; -*-

module stall_notice_deep {
  import stall_notice_fixtures.* from "./stall_notice_fixtures"
  import stall_notice(
    ISSUES = Set("A", "B"),
    LINE = defaultLine,
    SCENARIOS = deepScenarios,
    MAX_HEAD = 2,
    MAX_INFLIGHT = 2,
    MAIN_RULES = false,
    ALL_ROWS = false,
  ) as S from "./stall_notice"

  action init = S::init
  action step = S::step
  val safety = S::safety
  val onceForEachHead = S::onceForEachHead
  val toldOnlyConfirmed = S::toldOnlyConfirmed
  val noOlderRead = S::noOlderRead
  val markFollowsGitHub = S::markFollowsGitHub
  val noticeToOwner = S::noticeToOwner
  val roundGoesOn = S::roundGoesOn
  val noAskInRound = S::noAskInRound
  val mergerAsked = S::mergerAsked
  val mergedClean = S::mergedClean
  val toldInTime = S::toldInTime
  val noticeFollowsOwner = S::noticeFollowsOwner
  val livenessHeadDomain = S::livenessHeadDomain
  val noticeEligible = S::noticeEligible
  val noticeDeliveredOnRun = S::noticeDeliveredOnRun
  val askDeliveredOnRun = S::askDeliveredOnRun
  val pauseHoldsOutbox = S::pauseHoldsOutbox
  val toldInTimeWithoutAcceptance = S::toldInTimeWithoutAcceptance
  val toldInAdmitted = S::toldInAdmitted
  val toldInAwaitingChildren = S::toldInAwaitingChildren
  val toldInPlanning = S::toldInPlanning
  val toldInImplementing = S::toldInImplementing
  val toldInTesting = S::toldInTesting
  val toldInReviewing = S::toldInReviewing
  val toldInAccepting = S::toldInAccepting
  val toldInRetro = S::toldInRetro
  val toldInAwaitingPerson = S::toldInAwaitingPerson
  val toldInStep = S::toldInStep
  val askedInImplementing = S::askedInImplementing
  val mergerAskedOnEntry = S::mergerAskedOnEntry
  val toldTwoHeads = S::toldTwoHeads
  val oneNoticeAcrossBasePushes = S::oneNoticeAcrossBasePushes
  val confirmedAcrossRestart = S::confirmedAcrossRestart
  val clearedAndReturned = S::clearedAndReturned
  val unknownThenConfirmed = S::unknownThenConfirmed
  val lateReadDropped = S::lateReadDropped
  val noticeDropped = S::noticeDropped
  val askWithdrawnOnEntry = S::askWithdrawnOnEntry
  val askAfterReview = S::askAfterReview
  temporal told = S::told
  temporal toldDespiteALostEvent = S::toldDespiteALostEvent
  temporal toldWithoutEvents = S::toldWithoutEvents
  temporal toldWithoutGitHub = S::toldWithoutGitHub
  temporal toldWithoutReads = S::toldWithoutReads
  temporal toldWithoutTicks = S::toldWithoutTicks
  temporal toldWithoutOutbox = S::toldWithoutOutbox
  temporal toldWithoutSessions = S::toldWithoutSessions
  temporal toldWithoutResume = S::toldWithoutResume
  temporal toldWithoutListener = S::toldWithoutListener
  temporal toldWithoutHolds = S::toldWithoutHolds
  temporal toldWithoutConflictNotices = S::toldWithoutConflictNotices
}

module stall_notice_sim {
  import stall_notice_fixtures.* from "./stall_notice_fixtures"
  import stall_notice(
    ISSUES = Set("A", "B", "C", "D", "E", "F"),
    LINE = defaultLine,
    SCENARIOS = baseScenarios.union(Set({ issues: Set("A", "B", "C", "D", "E", "F"), line: defaultLine, held: Set(false, true), redeliver: true, maxInflight: 2, phases: allPhases, rules: allRules, conflicts: Set(true, false), limits: { head: 3, base: 30, lost: 1, restarts: 1, ruleFails: 2, back: 2, close: 1, crash: 2, holds: 4, adv: 99 } })),
    MAX_HEAD = 3,
    MAX_INFLIGHT = 2,
    MAIN_RULES = false,
    ALL_ROWS = false,
  ) as S from "./stall_notice"

  action init = S::init
  action step = S::step
  val safety = S::safety
  val onceForEachHead = S::onceForEachHead
  val toldOnlyConfirmed = S::toldOnlyConfirmed
  val noOlderRead = S::noOlderRead
  val markFollowsGitHub = S::markFollowsGitHub
  val noticeToOwner = S::noticeToOwner
  val roundGoesOn = S::roundGoesOn
  val noAskInRound = S::noAskInRound
  val mergerAsked = S::mergerAsked
  val mergedClean = S::mergedClean
  val toldInTime = S::toldInTime
  val noticeFollowsOwner = S::noticeFollowsOwner
  val livenessHeadDomain = S::livenessHeadDomain
  val noticeEligible = S::noticeEligible
  val noticeDeliveredOnRun = S::noticeDeliveredOnRun
  val askDeliveredOnRun = S::askDeliveredOnRun
  val pauseHoldsOutbox = S::pauseHoldsOutbox
  val toldInTimeWithoutAcceptance = S::toldInTimeWithoutAcceptance
  val toldInAdmitted = S::toldInAdmitted
  val toldInAwaitingChildren = S::toldInAwaitingChildren
  val toldInPlanning = S::toldInPlanning
  val toldInImplementing = S::toldInImplementing
  val toldInTesting = S::toldInTesting
  val toldInReviewing = S::toldInReviewing
  val toldInAccepting = S::toldInAccepting
  val toldInRetro = S::toldInRetro
  val toldInAwaitingPerson = S::toldInAwaitingPerson
  val toldInStep = S::toldInStep
  val askedInImplementing = S::askedInImplementing
  val mergerAskedOnEntry = S::mergerAskedOnEntry
  val toldTwoHeads = S::toldTwoHeads
  val oneNoticeAcrossBasePushes = S::oneNoticeAcrossBasePushes
  val confirmedAcrossRestart = S::confirmedAcrossRestart
  val clearedAndReturned = S::clearedAndReturned
  val unknownThenConfirmed = S::unknownThenConfirmed
  val lateReadDropped = S::lateReadDropped
  val noticeDropped = S::noticeDropped
  val askWithdrawnOnEntry = S::askWithdrawnOnEntry
  val askAfterReview = S::askAfterReview
  temporal told = S::told
  temporal toldDespiteALostEvent = S::toldDespiteALostEvent
  temporal toldWithoutEvents = S::toldWithoutEvents
  temporal toldWithoutGitHub = S::toldWithoutGitHub
  temporal toldWithoutReads = S::toldWithoutReads
  temporal toldWithoutTicks = S::toldWithoutTicks
  temporal toldWithoutOutbox = S::toldWithoutOutbox
  temporal toldWithoutSessions = S::toldWithoutSessions
  temporal toldWithoutResume = S::toldWithoutResume
  temporal toldWithoutListener = S::toldWithoutListener
  temporal toldWithoutHolds = S::toldWithoutHolds
  temporal toldWithoutConflictNotices = S::toldWithoutConflictNotices
}



/// Deep liveness keeps the lost-base/session controls and adds three heads and two shared-base PRs.
/// The full deep fixture still checks the phase/rule matrix and every independent hard case.
module stall_notice_deep_live {
  import stall_notice_fixtures.* from "./stall_notice_fixtures"
  import stall_notice(
    ISSUES = Set("A", "B"),
    LINE = defaultLine,
    SCENARIOS = deepLiveScenarios,
    MAX_HEAD = 2,
    MAX_INFLIGHT = 2,
    MAIN_RULES = false,
    ALL_ROWS = false,
  ) as S from "./stall_notice"

  action init = S::init
  action step = S::step
  val safety = S::safety
  val livenessHeadDomain = S::livenessHeadDomain
  temporal told = S::toldCurrentHead
  temporal toldDespiteALostEvent = S::toldDespiteALostEventCurrentHead
  temporal toldWithoutEvents = S::toldWithoutEventsCurrentHead
  temporal toldWithoutGitHub = S::toldWithoutGitHubCurrentHead
  temporal toldWithoutReads = S::toldWithoutReadsCurrentHead
  temporal toldWithoutTicks = S::toldWithoutTicksCurrentHead
  temporal toldWithoutOutbox = S::toldWithoutOutboxCurrentHead
  temporal toldWithoutSessions = S::toldWithoutSessionsCurrentHead
  temporal toldWithoutListener = S::toldWithoutListenerCurrentHead
  temporal toldWithoutResume = S::toldWithoutResumeCurrentHead
  temporal toldWithoutHolds = S::toldWithoutHoldsCurrentHead
  temporal toldWithoutConflictNotices = S::toldWithoutConflictNoticesCurrentHead
  temporal noReceiptInAdmitted = S::noReceiptInAdmitted
  temporal noReceiptInAwaitingChildren = S::noReceiptInAwaitingChildren
  temporal noReceiptInPlanningFirst = S::noReceiptInPlanningFirst
  temporal noReceiptInPlanningLast = S::noReceiptInPlanningLast
  temporal noReceiptInImplementing = S::noReceiptInImplementing
  temporal noReceiptInTesting = S::noReceiptInTesting
  temporal noReceiptInReviewing = S::noReceiptInReviewing
  temporal noReceiptInAccepting = S::noReceiptInAccepting
  temporal noReceiptInAcceptingBeforePlanner = S::noReceiptInAcceptingBeforePlanner
  temporal noReceiptInRetro = S::noReceiptInRetro
  temporal noReceiptInMerging = S::noReceiptInMerging
  temporal noReceiptInAwaitingPerson = S::noReceiptInAwaitingPerson
  temporal noReceiptInStep = S::noReceiptInStep
}


