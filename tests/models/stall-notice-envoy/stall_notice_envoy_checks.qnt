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

module stall_notice_envoy_fast {
  import stall_notice_envoy_scenarios as S from "./stall_notice_envoy_scenarios"
  import stall_notice_envoy(
    PRS=Set("A","B"),READS=Set(false,true),MAX_HEAD=2,MAX_BASE=2,MAX_LOST=1,MAX_REPEAT=1,
    MAX_CLOSE=1,MAX_OFFLINE=1,MAX_LEAVE=1,MAX_SUBSCRIBE=1,MAX_CRASH=1,
  ) as M from "./stall_notice_envoy"
  var mode: int
  var phase: int

  action init = {
    nondet choice = 0.to(19).oneOf()
    nondet conflicts = Set(false,true).oneOf()
    nondet subscribed = Set(false,true).oneOf()
    nondet reads = Set(false,true).oneOf()
    nondet basicLimits = Set({...S::idle,head:1},{...S::idle,base:1}).oneOf()
    val limits = if(choice==0) basicLimits
      else if(choice==1) {...S::idle,crash:1}
      else if(choice==2) {...S::idle,base:2}
      else if(choice==3) {...S::idle,crash:1,lateRecovery:1}
      else if(choice==4) {...S::idle,close:1}
      else if(choice==5) {...S::idle,leave:1,subscribe:1}
      else if(choice==13) {...S::idle,leave:1,subscribe:1,base:1}
      else if(choice==14) {...S::idle,offline:1}
      else if(choice==15) {...S::idle,head:1}
      else if(choice==17 or choice==18) {...S::idle,base:1}
      else S::idle
    all { mode'=choice,phase'=0,
      if(choice==12) M::initClaimClock
      else if(choice>=6 and choice<=11) M::initNamespaceCase(choice==7,if(choice==9) "0" else if(choice==10) "2147483648" else if(choice==11) "2147483647" else "1",choice==8)
      else M::initWithLimits(Map("A"->true),Map("A"->if(choice==0) conflicts else true),Map("A"->if(choice==0) subscribed else true),if(choice==0) reads else true,limits),
    }
  }
  action guidedStep = all {
    mode'=mode,phase'=if(mode>0 and phase<24) phase+1 else phase,
    any {
      all {mode==0,M::step},
      all {mode==12 and phase<20,M::claimClockStep},
      all {mode>=6 and mode<=11 and phase<20, any {
        all {phase==0,M::requestNamespace},
        all {phase==1,M::discoverNamespace},
        all {Set(2,6).contains(phase),M::readPass},
        all {Set(3,7).contains(phase),M::applyPass},
        all {Set(4,5).contains(phase),M::tick},
        all {phase==8,M::publishNamespace},
        all {phase==9,M::deliverNamespace},
        all {phase>=10 or (phase>0 and M::env.namespace.rejected),M::stutter},
      }},
      nondet i=Set("A").oneOf() any {
        all {Set((1,0),(2,0),(3,0),(4,0),(5,0)).contains((mode,phase)),M::applyHeadEvent(i)},
        all {Set((1,1),(2,1),(2,8),(2,13),(3,1),(4,1),(5,1)).contains((mode,phase)),M::compute(i)},
        all {Set((1,2),(1,6),(2,2),(2,9),(2,14),(2,18),(3,2),(3,6),(4,2),(4,6),(5,2),(5,6)).contains((mode,phase)),M::readStart(i)},
        all {Set((1,3),(1,7),(2,3),(2,10),(2,15),(2,19),(3,3),(3,7),(4,3),(4,7),(5,3),(5,7)).contains((mode,phase)),M::applyAnswer(i)},
        all {Set((1,4),(1,5),(2,4),(2,5),(2,16),(2,17),(3,4),(3,5),(4,4),(4,5),(5,4),(5,5)).contains((mode,phase)),M::tick},
        all {Set((1,8),(3,8)).contains((mode,phase)),M::crashOnPublish(i)},
        all {Set((1,9),(1,11),(3,9),(3,12),(4,9),(5,9),(5,13)).contains((mode,phase)),M::deliver(i)},
        all {Set((1,10),(3,11),(4,8),(5,8)).contains((mode,phase)),M::publish(i)},
        all {Set((2,6)).contains((mode,phase)),M::pushBaseWith(Map("A"->false),false)},
        all {Set((2,7),(2,12)).contains((mode,phase)),M::applyBaseEvent},
        all {Set((2,11)).contains((mode,phase)),M::pushBaseWith(Map("A"->true),false)},
        all {Set((3,10)).contains((mode,phase)),M::recoverPastDuplicateWindow(i)},
        all {mode==4 and phase==10,M::close(i)},
        all {mode==4 and Set(11,15).contains(phase),M::applyHeadEvent(i)},
        all {mode==4 and phase==12,M::closedRetentionPasses(i)},
        all {mode==4 and phase==13,M::prune(i)},
        all {mode==4 and phase==14,M::reopen(i)},
        all {mode==4 and phase==16,M::compute(i)},
        all {mode==4 and phase==17,M::readStart(i)},
        all {mode==4 and phase==18,M::applyAnswer(i)},
        all {mode==4 and phase==19,M::tick},
        all {Set((5,10)).contains((mode,phase)),M::leave(i)},
        all {Set((5,11)).contains((mode,phase)),M::subscribe(i)},
        all {Set((5,12)).contains((mode,phase)),M::copyToLateSubscriber(i)},
        all {(mode==1 and phase>=11 and phase<20) or (mode==3 and phase>=13 and phase<20) or (mode==5 and phase>=14 and phase<20),M::stutter},
        all {(Set(13,14,15,18,19).contains(mode)) and phase<24, any {
          all {phase==0,M::applyHeadEvent(i)},
          all {phase==1,M::compute(i)},
          all {Set(2,6).contains(phase),M::readStart(i)},
          all {Set(3,7).contains(phase),M::applyAnswer(i)},
          all {Set(4,5).contains(phase),M::tick},
          all {mode==13,any {
            all {phase==8,M::publish(i)},
            all {phase==9,M::deliver(i)},
            all {phase==10,M::leave(i)},
            all {phase==11,M::pushBaseWith(Map("A"->false),false)},
            all {phase==12,M::applyBaseEvent},
            all {phase==13,M::subscribe(i)},
            all {phase==14,M::scan(i)},
            all {phase>=15,M::stutter},
          }},
          all {mode==14,any {
            all {phase==8,M::offline(i)},
            all {phase==9,M::publish(i)},
            all {phase==10,M::online(i)},
            all {phase==11,M::deliver(i)},
            all {phase>=12,M::stutter},
          }},
          all {mode==15,any {
            all {Set(8,19).contains(phase),M::publish(i)},
            all {Set(9,20).contains(phase),M::deliver(i)},
            all {phase==10,M::pushHeadWith(i,true,false)},
            all {phase==11,M::applyHeadEvent(i)},
            all {phase==12,M::compute(i)},
            all {Set(13,17).contains(phase),M::readStart(i)},
            all {Set(14,18).contains(phase),M::applyAnswer(i)},
            all {Set(15,16).contains(phase),M::tick},
            all {phase>=21,M::stutter},
          }},
          all {mode==18,any {
            all {phase==8,M::publish(i)},
            all {phase==9,M::deliver(i)},
            all {phase==10,M::pushBaseWith(Map("A"->true),false)},
            all {phase==11,M::applyBaseEvent},
            all {phase==12,M::compute(i)},
            all {phase==13,M::readStart(i)},
            all {phase==14,M::applyAnswer(i)},
            all {phase>=15,M::stutter},
          }},
          all {mode==19,any {
            all {phase==8,M::publish(i)},
            all {phase==9,M::deliver(i)},
            all {phase==10,any {M::prune(i),M::stutter}},
            all {phase==11,M::scan(i)},
            all {Set(12,16).contains(phase),M::readStart(i)},
            all {Set(13,17).contains(phase),M::applyAnswer(i)},
            all {Set(14,15).contains(phase),M::tick},
            all {phase>=18,M::stutter},
          }},
        }},
        all {mode==16 and phase<24,any {
          all {phase==0,M::applyHeadEvent(i)},
          all {Set(1,5,10).contains(phase),M::readStart(i)},
          all {Set(2,6,11).contains(phase),M::applyAnswer(i)},
          all {Set(3,7,9).contains(phase),M::tick},
          all {phase==4,M::compute(i)},
          all {phase==8,M::scan(i)},
          all {phase==12,M::publish(i)},
          all {phase==13,M::deliver(i)},
          all {phase>=14,M::stutter},
        }},
        all {mode==17 and phase<24,any {
          all {phase==0,M::applyHeadEvent(i)},
          all {phase==1,M::compute(i)},
          all {phase==2,M::readStart(i)},
          all {phase==3,M::pushBaseWith(Map("A"->false),false)},
          all {phase==4,M::applyBaseEvent},
          all {phase==5,M::applyAnswer(i)},
          all {phase>=6,M::stutter},
        }},
      },
    },
  }
  action step = any {
    all {mode'=mode,phase'=phase,M::stutter},
    guidedStep,
  }
  val onceForEachHead = M::onceForEachHead
  val toldOnlyConfirmed = M::toldOnlyConfirmed
  val toldInTime = M::toldInTime
  val owedOnlySubscribed = M::owedOnlySubscribed
  val readsOnEachPush = M::readsOnEachPush
  val noTriggerLost = M::noTriggerLost
  observation toldOnce = M::toldOnce
  observation toldTwoHeads = M::toldTwoHeads
  observation oneEventAcrossBasePushes = M::oneEventAcrossBasePushes
  observation toldAfterABasePush = M::toldAfterABasePush
  observation unknownThenConfirmed = M::unknownThenConfirmed
  observation foundByScan = M::foundByScan
  observation republishDeduped = M::republishDeduped
  observation toldAfterOffline = M::toldAfterOffline
  observation staleAnswerKeptOwed = M::staleAnswerKeptOwed
  observation lateSubscriberTold = M::lateSubscriberTold
  val canonicalRepositoryIdentity = M::canonicalRepositoryIdentity
  val freshChunkClaims = M::freshChunkClaims
  val onceWithinDuplicateWindow = M::onceWithinDuplicateWindow
  val subscriberLeaseLive = M::subscriberLeaseLive
  val knownTriggersBlockStaleCopies = M::knownTriggersBlockStaleCopies
}


module stall_notice_envoy_claim_clock_replay {
  import stall_notice_envoy(
    PRS=Set("A","B"),READS=Set(true),MAX_HEAD=0,MAX_BASE=0,MAX_LOST=0,MAX_REPEAT=0,
    MAX_CLOSE=0,MAX_OFFLINE=0,MAX_LEAVE=0,MAX_SUBSCRIBE=0,MAX_CRASH=0,
  ) as M from "./stall_notice_envoy"
  action init = M::initClaimClock
  action step = M::claimClockStep
}
