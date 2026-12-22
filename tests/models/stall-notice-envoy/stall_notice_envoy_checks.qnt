// -*- mode: Bluespec; -*-
/// The model's instances at the models command's depths. Each instance fixes the
/// bounds of stall_notice_envoy; the README gives the reason for each number. The ci and sim
/// instances name each property the manifest checks, so the pipeline finds it in the module it runs.

module stall_notice_envoy_scenarios {
  pure val idle = {
    head:0,base:0,lost:0,repeat:0,close:0,offline:0,leave:0,subscribe:0,crash:0,
    lateRecovery:0,streamExpiry:false,scanDeadline:true,
  }
  pure val conflict = {conflicts:true,subscribed:true,reads:true,limits:idle,namespace:0,number:"1"}
  pure val nextHead = {...conflict,limits:{...idle,head:1}}
  pure val cleanBase = {...conflict,conflicts:false,limits:{...idle,base:1}}
  pure val repeatedBase = {...conflict,limits:{...idle,base:2}}
  pure val redelivery = {...conflict,limits:{...idle,repeat:1}}
  pure val terminal = {...conflict,limits:{...idle,close:1}}
  pure val offline = {...conflict,limits:{...idle,offline:1}}
  pure val newcomer = {...conflict,subscribed:false,limits:{...idle,subscribe:1}}
  pure val replacement = {...conflict,limits:{...idle,leave:1,subscribe:1}}
  pure val crashReplacement = {...replacement,limits:{...replacement.limits,crash:1}}
  pure val cleanReplacement = {...replacement,conflicts:false,limits:{...replacement.limits,base:1}}
  pure val inactiveHead = {...replacement,limits:{...replacement.limits,head:1}}
  pure val inactiveBase = {...replacement,limits:{...replacement.limits,base:1}}
  pure val inactiveReopen = {...replacement,limits:{...replacement.limits,close:1}}
  pure val lostBase = {...cleanBase,limits:{...cleanBase.limits,lost:1}}
  pure val returning = {...conflict,limits:{...idle,head:1,repeat:1,streamExpiry:true}}
  pure val lateRecovery = {...conflict,limits:{...idle,crash:1,lateRecovery:1}}
  pure val beforeChange = {...conflict,reads:false}
  pure val noSubscriber = {...conflict,subscribed:false}
  pure val unboundedScan = {...conflict,limits:{...idle,scanDeadline:false}}
  pure val ci = Set(
    conflict,nextHead,cleanBase,repeatedBase,redelivery,terminal,offline,newcomer,replacement,
    crashReplacement,cleanReplacement,lostBase,returning,lateRecovery,beforeChange,noSubscriber,unboundedScan,
    inactiveHead,inactiveBase,inactiveReopen,
    {...conflict,namespace:1}, {...conflict,namespace:2}, {...conflict,namespace:3},
    {...conflict,namespace:4,number:"0"}, {...conflict,namespace:5,number:"2147483648"}, {...conflict,namespace:6,number:"2147483647"},
    {...conflict,namespace:7},
  )
  pure val deep = ci.union(Set(
    {...conflict,limits:{...idle,head:2}},
    {...conflict,limits:{...idle,base:3}},
    {...conflict,limits:{...idle,repeat:2}},
    {...conflict,limits:{...idle,close:2}},
    {...conflict,limits:{...idle,offline:2}},
    {...conflict,limits:{...idle,leave:2,subscribe:2}},
    {...conflict,limits:{...idle,crash:2}},
    {...conflict,limits:{...idle,head:1,base:1}},
  ))
}


/// Larger scenario counts and a head/base interaction, not their full Cartesian product.
module stall_notice_envoy_deep {
  import stall_notice_envoy_scenarios as S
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


/// Three pull requests on one base, for the simulator: one push to the base owes reads of each
/// subscribed one, as #6082 made #4206, #4230 and #6058 conflict at once, and one pull request's
/// marks tell nothing of another's.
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

/// The instance Envoy's Go test replays (TestMergeStateAgreesWithTheModel): two pull requests under
/// Envoy's code with the change, with every environment action the Go test can state.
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

// A reachable scenario pins late-session receipts and a publication retry, independent of random coverage.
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

// Closed-state compaction preserves sent identity across a reopen at the same SHA. A merged
// record retires immediately. Both use the listener's production pruning path in Go replay.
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

// An open answer races a close; compaction restarts only the transient confirmation clock.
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

// S1 receives the head. S2's copy is stored but never consumed before the retirement time jump.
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

// Unrestricted single-head/single-base cases and reachable finite prefixes for the other fast checks.
module stall_notice_envoy_fast {
  import stall_notice_envoy_scenarios as S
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
        // A no-op lets the healthy dedupe control continue when there is nothing to deliver.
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

// The session prefixes are finite executions, followed by every operational continuation.
// Keeping them in step also avoids Quint's init/step action-sharing translation limitation.
module stall_notice_envoy_fast_liveness {
  import stall_notice_envoy_scenarios as S
  import stall_notice_envoy(
    PRS=Set("A"),READS=Set(false,true),MAX_HEAD=1,MAX_BASE=1,MAX_LOST=1,MAX_REPEAT=0,
    MAX_CLOSE=1,MAX_OFFLINE=0,MAX_LEAVE=1,MAX_SUBSCRIBE=1,MAX_CRASH=0,
  ) as M from "./stall_notice_envoy"
  var phase: int
  action init = {
    nondet scenario=0.to(4).oneOf()
    nondet reads=Set(false,true).oneOf()
    all {
      phase'=if(scenario==3) 0 else 12,
      M::initWithLimits(Map("A"->true),Map("A"->scenario!=1),Map("A"->true),if(scenario==0) reads else true,
        if(scenario==3) {...S::idle,leave:1,subscribe:1,close:1}
        else if(scenario==1) {...S::idle,base:1,lost:1}
        else if(scenario==2) {...S::idle,scanDeadline:false}
        else if(scenario==4) {...S::idle,head:1}
        else S::idle),
    }
  }
  action step = any {
      all {phase<12,phase'=phase+1,any {
        all {phase==0,M::applyHeadEvent("A")},
        all {phase==1,M::compute("A")},
        all {Set(2,6).contains(phase),M::readStart("A")},
        all {Set(3,7).contains(phase),M::applyAnswer("A")},
        all {Set(4,5).contains(phase),M::tick},
        all {phase==8,M::publish("A")},
        all {phase==9,M::deliver("A")},
        all {phase==10,M::leave("A")},
        all {phase==11,M::subscribe("A")},
      }},
      all {phase>=12,phase'=phase,M::step},
      all {phase'=phase,M::stutter},
  }
  temporal told = M::told
  temporal toldCurrent = M::toldCurrent
  temporal toldBeforeTheChange = M::toldBeforeTheChange or M::toldCurrentBeforeTheChange
  temporal toldDespiteALostEvent = M::toldDespiteALostEvent or M::toldCurrentDespiteALostEvent
  temporal toldWithoutEvents = M::toldWithoutEvents or M::toldCurrentWithoutEvents
  temporal toldWithoutGitHub = M::toldWithoutGitHub or M::toldCurrentWithoutGitHub
  temporal toldWithoutReads = M::toldWithoutReads or M::toldCurrentWithoutReads
  temporal toldWithoutTicks = M::toldWithoutTicks or M::toldCurrentWithoutTicks
  temporal toldWithoutPublish = M::toldWithoutPublish or M::toldCurrentWithoutPublish
  temporal toldWithoutSessions = M::toldWithoutSessions or M::toldCurrentWithoutSessions
  temporal toldWithoutLateCopies = M::toldWithoutLateCopies or M::toldCurrentWithoutLateCopies
  temporal toldWithoutScanDeadline = M::toldWithoutScanDeadline or M::toldCurrentWithoutScanDeadline
  temporal toldWithoutRetention = M::toldWithoutRetention or M::toldCurrentWithoutRetention
}
