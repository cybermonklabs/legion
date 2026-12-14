module stall_notice_fast_fixtures {
  pure val line = List("implementing", "testing", "reviewing", "accepting", "retro", "merging")
  pure val first = List("planning", "implementing", "testing", "reviewing", "accepting", "retro", "merging")
  pure val last = List("implementing", "testing", "reviewing", "accepting", "planning", "retro", "merging")
  pure val required = { unread: false, strict: false, required: true }
  pure val rules = Set(false, true).map(u => Set(false, true).map(s => Set(false, true).map(r => { unread: u, strict: s, required: r }))).flatten().flatten()
  pure val none = { head: 0, base: 0, lost: 0, restarts: 0, ruleFails: 0, back: 0, close: 0, crash: 0, holds: 0, adv: 0 }
  pure val basic = { issues: Set("A"), line: line, held: Set(false), redeliver: false, maxInflight: 1,
    phases: Set("testing"), rules: Set(required), conflicts: Set(true), limits: none }
  pure val owners = Set("admitted", "awaiting_person", "awaiting_children", "implementing", "testing", "reviewing", "accepting", "retro", "merging")
  pure val stepLine = List("implementing", "step", "step:linter", "accepting", "retro", "merging")
  // The steps ask under a rule that gives a reason (the required check: the fixture's conflicting
  // head starts no CI run) and tell under one that gives none; standing runs the other six rule
  // combinations through the same ConflictNeedsMerge.
  pure val steps = { ...basic, line: stepLine, phases: Set("step", "step:linter"), rules: Set(required, { ...required, required: false }), held: Set(false, true), limits: { ...none, adv: 1 } }
  pure val standing = { ...basic, phases: owners, rules: rules, held: Set(false, true) }
  pure val before = { ...basic, phases: Set("planning", "accepting"), line: first }
  pure val after = { ...basic, phases: Set("planning", "accepting"), line: last }
  pure val heads = { ...basic, limits: { ...none, head: 1 } }
  pure val bases = { ...basic, limits: { ...none, base: 2 } }
  pure val late = { ...basic, maxInflight: 2 }
  pure val duplicate = { ...basic, redeliver: true, limits: { ...none, base: 1 } }
  pure val restart = { ...basic, limits: { ...none, restarts: 1 } }
  pure val reentry = { ...basic, rules: Set({ ...required, required: false }), limits: { ...none, adv: 1, back: 1 } }
  pure val merger = { ...basic, phases: Set("retro"), conflicts: Set(true, false), limits: { ...none, adv: 1 } }
  pure val rulesFail = { ...basic, phases: Set("implementing", "testing"), limits: { ...none, ruleFails: 1 } }
  pure val implementing = { ...basic, phases: Set("implementing"), limits: { ...none, adv: 1 } }
  pure val sessions = { ...basic, limits: { ...none, crash: 1 } }
  pure val safetyCases = Set(standing, before, after, heads, bases, late, duplicate, restart, reentry, merger, rulesFail, implementing, sessions, steps)
  pure val lost = { ...basic, phases: Set("implementing"), conflicts: Set(false), limits: { ...none, base: 1, lost: 1 } }
  // A clean head in merging whose one base push may conflict it: merging's one read can answer
  // `unknown` before GitHub computes the conflict.
  pure val mergingBase = { ...basic, phases: Set("merging"), conflicts: Set(false), limits: { ...none, base: 1 } }
  pure val liveCases = Set({ ...basic, phases: owners }, before, after, heads, sessions, lost,
    { ...basic, phases: Set("reviewing"), held: Set(true) }, { ...basic, line: stepLine, phases: Set("step") }, mergingBase)
  // Accepting before a later planner, whose merge-forward notice alone tells the architect and is
  // kept through refusals while its conflict is owed: told through a pause and refusals,
  // toldWithoutListener, toldWithoutResume, toldInTimeWithoutAcceptance, pauseHoldsOutbox and its
  // fault read the interruptions here. An interruption only delays a delivery that a run can
  // already leave untaken, so the other fixtures need none.
  pure val interrupted = Set(after)
}

module stall_notice_fast {
  import stall_notice_fast_fixtures.* from "./stall_notice_fast"
  import stall_notice(ISSUES = Set("A"), LINE = line, SCENARIOS = safetyCases,
    MAX_HEAD = 1, MAX_INFLIGHT = 2, MAIN_RULES = false, ALL_ROWS = false, INTERRUPTIONS = interrupted) as S from "./stall_notice"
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
  temporal told = S::told
  temporal toldCurrentHead = S::toldCurrentHead
  temporal toldDespiteALostEvent = S::toldDespiteALostEvent
  temporal toldWithoutEvents = S::toldWithoutEvents
  temporal toldWithoutGitHub = S::toldWithoutGitHub
  temporal toldWithoutReads = S::toldWithoutReads
  temporal toldWithoutTicks = S::toldWithoutTicks
  temporal toldWithoutOutbox = S::toldWithoutOutbox
  temporal toldWithoutSessions = S::toldWithoutSessions
  temporal toldWithoutListener = S::toldWithoutListener
  temporal toldWithoutResume = S::toldWithoutResume
  temporal toldWithoutHolds = S::toldWithoutHolds
  temporal toldWithoutConflictNotices = S::toldWithoutConflictNotices
  temporal toldDespiteALostEventCurrentHead = S::toldDespiteALostEventCurrentHead
  temporal toldWithoutEventsCurrentHead = S::toldWithoutEventsCurrentHead
  temporal toldWithoutGitHubCurrentHead = S::toldWithoutGitHubCurrentHead
  temporal toldWithoutReadsCurrentHead = S::toldWithoutReadsCurrentHead
  temporal toldWithoutTicksCurrentHead = S::toldWithoutTicksCurrentHead
  temporal toldWithoutOutboxCurrentHead = S::toldWithoutOutboxCurrentHead
  temporal toldWithoutSessionsCurrentHead = S::toldWithoutSessionsCurrentHead
  temporal toldWithoutListenerCurrentHead = S::toldWithoutListenerCurrentHead
  temporal toldWithoutResumeCurrentHead = S::toldWithoutResumeCurrentHead
  temporal toldWithoutHoldsCurrentHead = S::toldWithoutHoldsCurrentHead
  temporal toldWithoutConflictNoticesCurrentHead = S::toldWithoutConflictNoticesCurrentHead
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
  observation toldInAdmitted = S::toldInAdmitted
  observation toldInAwaitingChildren = S::toldInAwaitingChildren
  observation toldInPlanning = S::toldInPlanning
  observation toldInImplementing = S::toldInImplementing
  observation toldInTesting = S::toldInTesting
  observation toldInReviewing = S::toldInReviewing
  observation toldInAccepting = S::toldInAccepting
  observation toldInRetro = S::toldInRetro
  observation toldInAwaitingPerson = S::toldInAwaitingPerson
  observation toldInStep = S::toldInStep
  observation askedInImplementing = S::askedInImplementing
  observation mergerAskedOnEntry = S::mergerAskedOnEntry
  observation toldTwoHeads = S::toldTwoHeads
  observation oneNoticeAcrossBasePushes = S::oneNoticeAcrossBasePushes
  observation confirmedAcrossRestart = S::confirmedAcrossRestart
  observation clearedAndReturned = S::clearedAndReturned
  observation unknownThenConfirmed = S::unknownThenConfirmed
  observation lateReadDropped = S::lateReadDropped
  observation noticeDropped = S::noticeDropped
  observation askWithdrawnOnEntry = S::askWithdrawnOnEntry
  observation askAfterReview = S::askAfterReview
}

module stall_notice_fast_live {
  import stall_notice_fast_fixtures.* from "./stall_notice_fast"
  import stall_notice(ISSUES = Set("A"), LINE = line, SCENARIOS = liveCases,
    MAX_HEAD = 1, MAX_INFLIGHT = 2, MAIN_RULES = false, ALL_ROWS = false, INTERRUPTIONS = interrupted) as S from "./stall_notice"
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
  temporal told = S::told
  temporal toldCurrentHead = S::toldCurrentHead
  temporal toldDespiteALostEvent = S::toldDespiteALostEvent
  temporal toldWithoutEvents = S::toldWithoutEvents
  temporal toldWithoutGitHub = S::toldWithoutGitHub
  temporal toldWithoutReads = S::toldWithoutReads
  temporal toldWithoutTicks = S::toldWithoutTicks
  temporal toldWithoutOutbox = S::toldWithoutOutbox
  temporal toldWithoutSessions = S::toldWithoutSessions
  temporal toldWithoutListener = S::toldWithoutListener
  temporal toldWithoutResume = S::toldWithoutResume
  temporal toldWithoutHolds = S::toldWithoutHolds
  temporal toldWithoutConflictNotices = S::toldWithoutConflictNotices
  temporal toldDespiteALostEventCurrentHead = S::toldDespiteALostEventCurrentHead
  temporal toldWithoutEventsCurrentHead = S::toldWithoutEventsCurrentHead
  temporal toldWithoutGitHubCurrentHead = S::toldWithoutGitHubCurrentHead
  temporal toldWithoutReadsCurrentHead = S::toldWithoutReadsCurrentHead
  temporal toldWithoutTicksCurrentHead = S::toldWithoutTicksCurrentHead
  temporal toldWithoutOutboxCurrentHead = S::toldWithoutOutboxCurrentHead
  temporal toldWithoutSessionsCurrentHead = S::toldWithoutSessionsCurrentHead
  temporal toldWithoutListenerCurrentHead = S::toldWithoutListenerCurrentHead
  temporal toldWithoutResumeCurrentHead = S::toldWithoutResumeCurrentHead
  temporal toldWithoutHoldsCurrentHead = S::toldWithoutHoldsCurrentHead
  temporal toldWithoutConflictNoticesCurrentHead = S::toldWithoutConflictNoticesCurrentHead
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
  observation toldInAdmitted = S::toldInAdmitted
  observation toldInAwaitingChildren = S::toldInAwaitingChildren
  observation toldInPlanning = S::toldInPlanning
  observation toldInImplementing = S::toldInImplementing
  observation toldInTesting = S::toldInTesting
  observation toldInReviewing = S::toldInReviewing
  observation toldInAccepting = S::toldInAccepting
  observation toldInRetro = S::toldInRetro
  observation toldInAwaitingPerson = S::toldInAwaitingPerson
  observation toldInStep = S::toldInStep
  observation askedInImplementing = S::askedInImplementing
  observation mergerAskedOnEntry = S::mergerAskedOnEntry
  observation toldTwoHeads = S::toldTwoHeads
  observation oneNoticeAcrossBasePushes = S::oneNoticeAcrossBasePushes
  observation confirmedAcrossRestart = S::confirmedAcrossRestart
  observation clearedAndReturned = S::clearedAndReturned
  observation unknownThenConfirmed = S::unknownThenConfirmed
  observation lateReadDropped = S::lateReadDropped
  observation noticeDropped = S::noticeDropped
  observation askWithdrawnOnEntry = S::askWithdrawnOnEntry
  observation askAfterReview = S::askAfterReview
}
