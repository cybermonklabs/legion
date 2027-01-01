// -*- mode: Bluespec; -*-

module stall_notice_envoy_deep {
  import stall_notice_envoy_scenarios as S from "./stall_notice_envoy_scenarios"
  import stall_notice_envoy(
    PRS=Set("A","B"),READS=Set(false,true),MAX_HEAD=2,MAX_BASE=3,
    MAX_LOST=1,MAX_REPEAT=2,MAX_CLOSE=2,MAX_OFFLINE=2,
    MAX_LEAVE=2,MAX_SUBSCRIBE=2,MAX_CRASH=2,
  ) as M from "./stall_notice_envoy"
  action init = {
    nondet scenario = S::deep.oneOf()
    if (scenario.namespace==7) M::initClaimClock
    else if (scenario.namespace>0) M::initNamespaceCase(scenario.namespace==2,scenario.number,scenario.namespace==3)
    else M::initWithLimits(Map("A"->true),Map("A"->scenario.conflicts),Map("A"->scenario.subscribed),scenario.reads,scenario.limits)
  }
  action step = M::step
  val onceForEachHead = M::onceForEachHead
  val toldOnlyConfirmed = M::toldOnlyConfirmed
  val toldInTime = M::toldInTime
  val owedOnlySubscribed = M::owedOnlySubscribed
  val readsOnEachPush = M::readsOnEachPush
  val noTriggerLost = M::noTriggerLost
  val canonicalRepositoryIdentity = M::canonicalRepositoryIdentity
  val freshChunkClaims = M::freshChunkClaims
  val onceWithinDuplicateWindow = M::onceWithinDuplicateWindow
  val safety = M::safety
  val toldOnce = M::toldOnce
  val toldTwoHeads = M::toldTwoHeads
  val oneEventAcrossBasePushes = M::oneEventAcrossBasePushes
  val toldAfterABasePush = M::toldAfterABasePush
  val unknownThenConfirmed = M::unknownThenConfirmed
  val foundByScan = M::foundByScan
  val republishDeduped = M::republishDeduped
  val toldAfterOffline = M::toldAfterOffline
  val staleAnswerKeptOwed = M::staleAnswerKeptOwed
  val lateSubscriberTold = M::lateSubscriberTold
  temporal told = M::toldCurrent
  temporal toldCurrent = M::toldCurrent
  temporal toldBeforeTheChange = M::toldCurrentBeforeTheChange
  temporal toldDespiteALostEvent = M::toldCurrentDespiteALostEvent
  temporal toldWithoutEvents = M::toldCurrentWithoutEvents
  temporal toldWithoutGitHub = M::toldCurrentWithoutGitHub
  temporal toldWithoutReads = M::toldCurrentWithoutReads
  temporal toldWithoutTicks = M::toldCurrentWithoutTicks
  temporal toldWithoutPublish = M::toldCurrentWithoutPublish
  temporal toldWithoutSessions = M::toldCurrentWithoutSessions
  temporal toldWithoutLateCopies = M::toldWithoutLateCopies or M::toldCurrentWithoutLateCopies
  temporal toldWithoutScanDeadline = M::toldCurrentWithoutScanDeadline
  temporal toldWithoutRetention = M::toldCurrentWithoutRetention
  val subscriberLeaseLive = M::subscriberLeaseLive
  val knownTriggersBlockStaleCopies = M::knownTriggersBlockStaleCopies
}


module stall_notice_envoy_sim {
  import stall_notice_envoy(
    PRS = Set("A", "B", "C"),
    READS = Set(false, true),
    MAX_HEAD = 3,
    MAX_BASE = 6,
    MAX_LOST = 1,
    MAX_REPEAT = 1,
    MAX_CLOSE = 1,
    MAX_OFFLINE = 2,
    MAX_LEAVE = 1,
    MAX_SUBSCRIBE = 1,
    MAX_CRASH = 1,
  ) as M from "./stall_notice_envoy"

  action init = M::init
  action step = M::step
  val onceForEachHead = M::onceForEachHead
  val toldOnlyConfirmed = M::toldOnlyConfirmed
  val toldInTime = M::toldInTime
  val owedOnlySubscribed = M::owedOnlySubscribed
  val readsOnEachPush = M::readsOnEachPush
  val noTriggerLost = M::noTriggerLost
  val canonicalRepositoryIdentity = M::canonicalRepositoryIdentity
  val freshChunkClaims = M::freshChunkClaims
  val onceWithinDuplicateWindow = M::onceWithinDuplicateWindow
  val safety = M::safety
  val toldOnce = M::toldOnce
  val toldTwoHeads = M::toldTwoHeads
  val oneEventAcrossBasePushes = M::oneEventAcrossBasePushes
  val toldAfterABasePush = M::toldAfterABasePush
  val subscriberLeaseLive = M::subscriberLeaseLive
  val knownTriggersBlockStaleCopies = M::knownTriggersBlockStaleCopies
  val unknownThenConfirmed = M::unknownThenConfirmed
  val foundByScan = M::foundByScan
  val republishDeduped = M::republishDeduped
  val toldAfterOffline = M::toldAfterOffline
  val staleAnswerKeptOwed = M::staleAnswerKeptOwed
  val lateSubscriberTold = M::lateSubscriberTold
  temporal told = M::told
  temporal toldCurrent = M::toldCurrent
  temporal toldBeforeTheChange = M::toldBeforeTheChange
  temporal toldDespiteALostEvent = M::toldDespiteALostEvent
  temporal toldWithoutEvents = M::toldWithoutEvents
  temporal toldWithoutGitHub = M::toldWithoutGitHub
  temporal toldWithoutReads = M::toldWithoutReads
  temporal toldWithoutTicks = M::toldWithoutTicks
  temporal toldWithoutPublish = M::toldWithoutPublish
  temporal toldWithoutSessions = M::toldWithoutSessions
  temporal toldWithoutLateCopies = M::toldWithoutLateCopies
  temporal toldWithoutScanDeadline = M::toldWithoutScanDeadline
  temporal toldWithoutRetention = M::toldWithoutRetention
}

module stall_notice_envoy_conformance {
  import stall_notice_envoy(
    PRS = Set("A", "B"),
    READS = Set(true),
    MAX_HEAD = 3,
    MAX_BASE = 3,
    MAX_LOST = 1,
    MAX_REPEAT = 1,
    MAX_CLOSE = 1,
    MAX_OFFLINE = 1,
    MAX_LEAVE = 1,
    MAX_SUBSCRIBE = 1,
    MAX_CRASH = 1,
  ) as M from "./stall_notice_envoy"
  action init = M::init
  action step = any {
    nondet i = Set("A", "B").oneOf() any {
      M::pushHead(i), M::returnHead(i), M::compute(i), M::sameHeadEvent(i), M::close(i), M::reopen(i),
      M::offline(i), M::online(i), M::leave(i), M::subscribe(i), M::deliver(i),
      M::applyHeadEvent(i), M::scan(i), M::copyToLateSubscriber(i), M::publish(i), M::crashOnPublish(i),
    },
    M::pushBase, M::stutter, M::applyBaseEvent, M::tick, M::readPass, M::applyPass,
  }
}

module stall_notice_envoy_delivery_replay {
  import stall_notice_envoy(
    PRS=Set("A"),READS=Set(true),MAX_HEAD=1,MAX_BASE=0,MAX_LOST=0,MAX_REPEAT=0,
    MAX_CLOSE=0,MAX_OFFLINE=0,MAX_LEAVE=1,MAX_SUBSCRIBE=1,MAX_CRASH=1,
  ) as M from "./stall_notice_envoy"
  var phase: int
  action init = all { phase'=0, M::initWith(Map("A"->true),Map("A"->true),Map("A"->true),true) }
  action step = all {
    phase < 27,
    phase'=phase+1,
    nondet i = Set("A").oneOf() any {
      all { Set(0,15).contains(phase), M::applyHeadEvent(i) },
      all { Set(1,16).contains(phase), M::compute(i) },
      all { Set(2,6,17,21).contains(phase), M::readPass },
      all { Set(3,7,18,22).contains(phase), M::applyPass },
      all { Set(4,5,19,20).contains(phase), M::tick },
      all { Set(8,25).contains(phase), M::publish(i) },
      all { Set(9,13,24).contains(phase), M::deliver(i) },
      all { phase==10, M::leave(i) },
      all { phase==11, M::subscribe(i) },
      all { phase==12, M::copyToLateSubscriber(i) },
      all { phase==14, M::pushHeadWith(i,true,false) },
      all { phase==23, M::crashOnPublish(i) },
      all { phase==26, M::stutter },
    },
  }
}

module stall_notice_envoy_lifetime_replay {
  import stall_notice_envoy(
    PRS=Set("A"),READS=Set(true),MAX_HEAD=0,MAX_BASE=0,MAX_LOST=0,MAX_REPEAT=0,
    MAX_CLOSE=2,MAX_OFFLINE=0,MAX_LEAVE=0,MAX_SUBSCRIBE=0,MAX_CRASH=0,
  ) as M from "./stall_notice_envoy"
  var phase: int
  action init = all { phase'=0, M::initWith(Map("A"->true),Map("A"->true),Map("A"->true),true) }
  action step = all {
    phase < 28,
    phase'=phase+1,
    nondet i = Set("A").oneOf() any {
      all { Set(0,11,15,26).contains(phase), M::applyHeadEvent(i) },
      all { Set(1,16).contains(phase), M::compute(i) },
      all { Set(2,6,17,21).contains(phase), M::readPass },
      all { Set(3,7,18,22).contains(phase), M::applyPass },
      all { Set(4,5,19,20).contains(phase), M::tick },
	  all { phase==8, M::publish(i) },
	  all { phase==9, M::deliver(i) },
	  all { Set(23,24).contains(phase), M::stutter },
      all { phase==10, M::close(i) },
      all { phase==12, M::closedRetentionPasses(i) },
      all { Set(13,27).contains(phase), M::prune(i) },
      all { phase==14, M::reopen(i) },
      all { phase==25, M::merge(i) },
    },
  }
}

module stall_notice_envoy_compacted_confirmation_replay {
  import stall_notice_envoy(
    PRS=Set("A"),READS=Set(true),MAX_HEAD=0,MAX_BASE=0,MAX_LOST=0,MAX_REPEAT=0,
    MAX_CLOSE=1,MAX_OFFLINE=0,MAX_LEAVE=0,MAX_SUBSCRIBE=0,MAX_CRASH=0,
  ) as M from "./stall_notice_envoy"
  var phase: int
  action init = all {phase'=0,M::initWith(Map("A"->true),Map("A"->true),Map("A"->true),true)}
  action step = all {
    phase<23,phase'=phase+1,
    nondet i=Set("A").oneOf() any {
      all {Set(0,7).contains(phase),M::compute(i)},
      all {Set(1,5,10).contains(phase),M::applyHeadEvent(i)},
      all {Set(2,14,19).contains(phase),M::readPass},
      all {Set(4,15,20).contains(phase),M::applyPass},
      all {phase==3,M::close(i)},
      all {phase==6,M::reopen(i)},
      all {phase==8,M::closedRetentionPasses(i)},
      all {phase==9,M::prune(i)},
      all {Set(11,16).contains(phase),M::scan(i)},
      all {Set(12,13,17,18).contains(phase),M::tick},
      all {phase==21,M::publish(i)},
      all {phase==22,M::deliver(i)},
    },
  }
}

module stall_notice_envoy_unread_expiry_replay {
  import stall_notice_envoy(
    PRS=Set("A"),READS=Set(true),MAX_HEAD=0,MAX_BASE=0,MAX_LOST=0,MAX_REPEAT=0,
    MAX_CLOSE=1,MAX_OFFLINE=0,MAX_LEAVE=1,MAX_SUBSCRIBE=1,MAX_CRASH=0,
  ) as M from "./stall_notice_envoy"
  var phase: int
  action init = all {phase'=0,M::initWith(Map("A"->true),Map("A"->true),Map("A"->true),true)}
  action step = all {
    phase<17,phase'=phase+1,
    nondet i=Set("A").oneOf() any {
      all {phase==0,M::compute(i)},
      all {Set(1,14).contains(phase),M::applyHeadEvent(i)},
      all {Set(2,6).contains(phase),M::readPass},
      all {Set(3,7).contains(phase),M::applyPass},
      all {Set(4,5).contains(phase),M::tick},
      all {phase==8,M::publish(i)},
      all {phase==9,M::deliver(i)},
      all {phase==10,M::leave(i)},
      all {phase==11,M::subscribe(i)},
      all {phase==12,M::copyToLateSubscriber(i)},
      all {phase==13,M::close(i)},
      all {phase==15,M::closedRetentionPasses(i)},
      all {phase==16,M::prune(i)},
    },
  }
}

module stall_notice_envoy_claim_clock_replay {
  import stall_notice_envoy(
    PRS=Set("A","B"),READS=Set(true),MAX_HEAD=0,MAX_BASE=0,MAX_LOST=0,MAX_REPEAT=0,
    MAX_CLOSE=0,MAX_OFFLINE=0,MAX_LEAVE=0,MAX_SUBSCRIBE=0,MAX_CRASH=0,
  ) as M from "./stall_notice_envoy"
  action init = M::initClaimClock
  action step = M::claimClockStep
}
